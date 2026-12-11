package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

type client struct {
	input      io.Writer
	output     io.Reader
	diagnostic func(error) error

	nextID atomic.Uint64
	send   chan nsqlagent.Request

	mu      sync.Mutex
	pending map[uint64]chan nsqlagent.Response

	done     chan struct{}
	failOnce sync.Once
	closedIn sync.Once
	err      error
}

func newClient(r io.Reader, w io.Writer, diagnostic func(error) error) *client {
	c := &client{
		input: w, output: r, diagnostic: diagnostic,
		send: make(chan nsqlagent.Request), pending: make(map[uint64]chan nsqlagent.Response),
		done: make(chan struct{}),
	}
	go c.read()
	go c.write()
	return c
}

func (c *client) read() {
	reader := bufio.NewReader(c.output)
	for {
		line, err := nsqlagent.ReadFrame(reader)
		if err != nil {
			// 关闭 stdin 通知仍在运行的 agent，并让进程有机会写完 stderr。
			c.closeInput()
			c.transportError(err)
			return
		}
		var reply nsqlagent.Response
		err = json.Unmarshal(line, &reply)
		if err != nil || !utf8.Valid(line) || reply.JSONRPC != nsqlagent.JSONRPCVersion ||
			(reply.Error == nil) == (reply.Result == nil) {
			c.transportError(errors.New("无效的 JSON-RPC 响应"))
			return
		}
		id, err := strconv.ParseUint(string(reply.ID), 10, 64)
		if err != nil || id == 0 {
			c.transportError(errors.New("无效的响应 ID"))
			return
		}
		c.mu.Lock()
		if pending := c.pending[id]; pending != nil {
			pending <- reply
			delete(c.pending, id)
		}
		c.mu.Unlock()
	}
}

func (c *client) write() {
	encoder := json.NewEncoder(c.input)
	for {
		select {
		case <-c.done:
			return
		case request := <-c.send:
			if err := encoder.Encode(request); err != nil {
				c.transportError(err)
				return
			}
		}
	}
}

func (c *client) transportError(err error) {
	c.closeInput()
	if c.diagnostic != nil {
		err = c.diagnostic(err)
	} else {
		err = fmt.Errorf("agent 通信中断: %w", err)
	}
	c.fail(err)
}

func (c *client) fail(err error) {
	c.failOnce.Do(func() {
		c.err = err
		close(c.done)
		c.closeInput()
		if closer, ok := c.output.(io.Closer); ok {
			_ = closer.Close()
		}
	})
}

func (c *client) closeInput() {
	c.closedIn.Do(func() {
		if closer, ok := c.input.(io.Closer); ok {
			_ = closer.Close()
		}
	})
}

func (c *client) sendRequest(ctx context.Context, request nsqlagent.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-c.done:
		return c.err
	default:
	}
	select {
	case <-c.done:
		return c.err
	case <-ctx.Done():
		return ctx.Err()
	case c.send <- request:
		return nil
	}
}

func (c *client) call(ctx context.Context, method string, params, result any) error {
	select {
	case <-c.done:
		return c.err
	default:
	}
	var raw json.RawMessage
	if params != nil {
		var err error
		raw, err = json.Marshal(params)
		if err != nil {
			return err
		}
	}

	id := c.nextID.Add(1)
	rawID := json.RawMessage(strconv.AppendUint(nil, id, 10))
	response := make(chan nsqlagent.Response, 1)
	c.mu.Lock()
	c.pending[id] = response
	c.mu.Unlock()
	if err := c.sendRequest(ctx, nsqlagent.Request{
		JSONRPC: nsqlagent.JSONRPCVersion, ID: rawID, Method: method, Params: raw,
	}); err != nil {
		c.forget(id)
		return err
	}

	var reply nsqlagent.Response
	select {
	case reply = <-response:
	case <-c.done:
		// 读端可能刚收到响应，随后才发现 EOF。
		select {
		case reply = <-response:
		default:
			c.forget(id)
			return c.err
		}
	case <-ctx.Done():
		go c.cancelRequest(id, rawID, method, response)
		return ctx.Err()
	}
	if reply.Error != nil {
		if reply.Error.Code == nsqlagent.CodeCanceled && ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New(reply.Error.Message)
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, result); err != nil {
		return fmt.Errorf("无法解析 agent 的 %s 响应: %w", method, err)
	}
	return nil
}

func (c *client) forget(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *client) cancelRequest(id uint64, rawID json.RawMessage, method string, response <-chan nsqlagent.Response) {
	defer c.forget(id)
	ctx, cancel := backgroundCall()
	defer cancel()
	params, _ := json.Marshal(nsqlagent.CancelParams{ID: rawID})
	err := c.sendRequest(ctx, nsqlagent.Request{
		JSONRPC: nsqlagent.JSONRPCVersion, Method: "$/cancelRequest", Params: params,
	})
	if err != nil || (method != "query" && method != "queryEditable") {
		return
	}
	// 如果成功响应与取消交错，回收调用方没有收到的远端游标。
	select {
	case reply := <-response:
		var query nsqlagent.QueryResult
		if reply.Error == nil && json.Unmarshal(reply.Result, &query) == nil && query.Cursor > 0 {
			_ = c.call(ctx, "closeCursor", nsqlagent.CursorParams{Cursor: query.Cursor}, nil)
		}
	case <-ctx.Done():
	case <-c.done:
	}
}
