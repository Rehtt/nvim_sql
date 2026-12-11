package agent

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

const fetchSize = 256

type cursor struct {
	rpc     *client
	id      int64
	columns []string

	fetchMu sync.Mutex
	buffer  [][]nsqlagent.Value
	eof     bool

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

var _ db.Cursor = (*cursor)(nil)

func (c *cursor) Columns() []string { return c.columns }

func (c *cursor) Fetch(ctx context.Context, yield func([]any) bool) error {
	c.fetchMu.Lock()
	defer c.fetchMu.Unlock()
	return db.FetchRows(ctx, func() ([]any, error) { return c.next(ctx) }, yield)
}

func (c *cursor) next(ctx context.Context) ([]any, error) {
	if c.closed.Load() {
		return nil, io.EOF
	}
	if len(c.buffer) == 0 {
		if c.eof {
			return nil, io.EOF
		}
		var result nsqlagent.FetchResult
		err := c.rpc.call(ctx, "fetch", nsqlagent.FetchParams{Cursor: c.id, Max: fetchSize}, &result)
		if err != nil {
			return nil, err
		}
		c.buffer, c.eof = result.Rows, result.EOF
		if len(c.buffer) == 0 {
			if c.eof {
				return nil, io.EOF
			}
			return nil, errors.New("agent 返回了空批次且游标尚未读完")
		}
	}

	values := c.buffer[0]
	c.buffer[0] = nil
	c.buffer = c.buffer[1:]
	if len(values) < len(c.columns) {
		return nil, errors.New("agent 返回的行缺少结果列")
	}
	row := make([]any, len(values))
	for i, value := range values {
		row[i] = value.Any
	}
	return row, nil
}

func (c *cursor) Close() error {
	// 工作台可以在 yield 中关闭游标，因此这里不获取 fetchMu。
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		ctx, cancel := backgroundCall()
		defer cancel()
		c.closeErr = c.rpc.call(ctx, "closeCursor", nsqlagent.CursorParams{Cursor: c.id}, nil)
	})
	return c.closeErr
}
