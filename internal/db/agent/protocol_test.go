package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

type blockingQuery struct {
	db.Conn
	started chan struct{}
	closed  chan struct{}
}

func (b blockingQuery) Query(ctx context.Context, sql string) (db.Cursor, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (b blockingQuery) Close() error {
	err := b.Conn.Close()
	close(b.closed)
	return err
}

func TestPipeDisconnect(t *testing.T) {
	backend := blockingQuery{Conn: testSQLite(t), started: make(chan struct{}, 2), closed: make(chan struct{})}
	pipes := servePipes(t, func(context.Context, nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		return backend, nil
	})
	conn := dialPipes(t, pipes, Options{})

	failures := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := conn.Query(t.Context(), "SELECT 1")
			failures <- err
		}()
	}
	await(t, backend.started)
	await(t, backend.started)
	if err := pipes.abort.Close(); err != nil {
		t.Fatal(err)
	}
	first, second := await(t, failures), await(t, failures)
	if first == nil || first != second {
		t.Fatalf("挂起调用得到 %v 和 %v", first, second)
	}
	if _, err := conn.Relations(); err != first {
		t.Fatalf("后续调用得到 %v，预期 %v", err, first)
	}
	if got := conn.QuoteIdent(`a"b`); got != `"a""b"` {
		t.Fatalf("断开后 QuoteIdent 返回 %q", got)
	}
	if got := conn.IdentKey("UPPER"); got != "UPPER" {
		t.Fatalf("断开后 IdentKey 返回 %q", got)
	}
	await(t, pipes.done)
	await(t, backend.closed)
}

func TestWireErrorsAndCancellation(t *testing.T) {
	backend := blockingQuery{Conn: testSQLite(t), started: make(chan struct{}, 1), closed: make(chan struct{})}
	pipes := servePipes(t, func(context.Context, nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		return backend, nil
	})
	rawResponses := make(chan []byte, 1)
	go func() {
		defer close(rawResponses)
		reader := bufio.NewReader(pipes.output)
		for {
			line, err := nsqlagent.ReadFrame(reader)
			if err != nil {
				return
			}
			select {
			case rawResponses <- line:
			case <-t.Context().Done():
				return
			}
		}
	}()
	send := func(request string) {
		t.Helper()
		if _, err := io.WriteString(pipes.input, request+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	checkReply := func(id string, code int) nsqlagent.Response {
		t.Helper()
		line := await(t, rawResponses)
		var reply nsqlagent.Response
		if err := json.Unmarshal(line, &reply); err != nil || string(reply.ID) != id {
			t.Fatalf("预期响应 ID %s，得到 %q，错误 %v", id, line, err)
		}
		if code == 0 && (reply.Error != nil || reply.Result == nil) ||
			code != 0 && (reply.Error == nil || reply.Error.Code != code || reply.Result != nil) {
			t.Fatalf("预期错误码 %d，响应为 %s", code, line)
		}
		return reply
	}
	send(`{`)
	checkReply("null", nsqlagent.CodeParseError)
	send(`{"jsonrpc":"1.0","id":1,"method":"initialize"}`)
	checkReply("null", nsqlagent.CodeInvalidRequest)
	send(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocol_version":2,"options":{},"config_dir":""}}`)
	checkReply("2", nsqlagent.CodeInvalidParams)
	send(`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocol_version":1,"options":{},"config_dir":""}}`)
	checkReply("3", 0)
	send(`{"jsonrpc":"2.0","id":4,"method":"unknown"}`)
	checkReply("4", nsqlagent.CodeMethodNotFound)
	send(`{"jsonrpc":"2.0","id":5,"method":"query","params":{"sql":123}}`)
	checkReply("5", nsqlagent.CodeInvalidParams)
	send(`{"jsonrpc":"2.0","id":6,"method":"previewQuery","params":{"relation":{"name":"sample"}}}`)
	checkReply("6", nsqlagent.CodeInvalidParams)
	for _, method := range []string{
		"queryEditable", "rowSQL", "applyRows", "literal", "columnTypes", "checkColumn",
		"createTableSQL", "tableDef", "alterTableSQL", "applyDDL", "ddl",
	} {
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":8,"method":%q}`, method))
		checkReply("8", nsqlagent.CodeMethodNotFound)
	}
	send(`{"jsonrpc":"2.0","id":"wait","method":"query","params":{"sql":"SELECT 1"}}`)
	await(t, backend.started)
	send(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":"\u0077ait"}}`)
	checkReply(`"wait"`, nsqlagent.CodeCanceled)
	send(`{"jsonrpc":"2.0","id":7,"method":"shutdown"}`)
	if reply := checkReply("7", 0); string(reply.Result) != "null" {
		t.Fatalf("shutdown 结果为 %s", reply.Result)
	}
	await(t, backend.closed)
	if err := pipes.input.Close(); err != nil {
		t.Fatal(err)
	}
	await(t, pipes.done)
	if pipes.err != nil {
		t.Fatal(pipes.err)
	}
}

func TestStderrTail(t *testing.T) {
	var tail stderrTail
	_, _ = fmt.Fprint(&tail, strings.Repeat("a", stderrSize+1))
	_, _ = fmt.Fprint(&tail, strings.Repeat("b", stderrSize-1))
	if got := tail.String(); got != "a"+strings.Repeat("b", stderrSize-1) {
		t.Fatalf("日志尾部长度 %d 或内容不正确", len(got))
	}
}
