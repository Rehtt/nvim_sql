package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Rehtt/nvim_sql/internal/db"
)

type result struct {
	rows       db.Cursor
	columns    []string
	data       [][]any // Raw values as the cursor returned them.
	query      string
	previewSQL string // 不含 LIMIT/OFFSET 的结构树预览语句。
	truncated  bool
	edit       *db.RowDraft
}

func startQuery(ctx context.Context, conn db.Conn, query string) (*result, error) {
	if strings.IndexByte(query, 0) >= 0 {
		return nil, fmt.Errorf("SQL 不能包含 NUL 字符")
	}
	if !db.HasStatement(query) {
		return nil, nil
	}
	if editor, ok := conn.(db.RowEditor); ok {
		rows, draft, err := editor.QueryEditable(ctx, query)
		if err != nil {
			return nil, err
		}
		if rows != nil {
			return &result{rows: rows, columns: rows.Columns(), query: query, edit: draft}, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return &result{rows: rows, columns: rows.Columns(), query: query}, nil
}

func (r *result) close() error {
	if r != nil && r.rows != nil {
		err := r.rows.Close()
		r.rows = nil
		return err
	}
	return nil
}

func (r *result) discard(ctx context.Context) error {
	// Step once to execute lazy SQLite statements. Close inside Fetch so its
	// cancellation handler stays active while MySQL or PostgreSQL drains rows.
	var closeErr error
	err := r.rows.Fetch(ctx, func([]any) bool {
		closeErr = r.close()
		return false
	})
	if err == io.EOF {
		err = nil
	}
	if r.rows != nil {
		closeErr = r.close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(err, closeErr)
}

// Keep one lookahead row so an exact multiple has no empty final page.
func (r *result) readPage(ctx context.Context, start, size int) error {
	if len(r.data)-start > size {
		return nil
	}
	return r.fetch(ctx, func() bool { return len(r.data)-start <= size })
}
func (r *result) readAll(ctx context.Context) error {
	if r.truncated {
		return fmt.Errorf("游标已中断，请重新执行查询后导出")
	}
	return r.fetch(ctx, func() bool { return true })
}
func (r *result) fetch(ctx context.Context, more func() bool) error {
	if r.rows == nil {
		return nil
	}
	err := r.rows.Fetch(ctx, func(values []any) bool { r.appendRow(values); return more() })
	if err != nil {
		r.close()
		if err == io.EOF {
			return nil
		}
		r.truncated = true
	}
	return err
}
func (r *result) appendRow(values []any) {
	if r.edit != nil {
		snapshot := make([]any, len(r.edit.SnapshotFields))
		for i, field := range r.edit.SnapshotFields {
			snapshot[i] = values[field]
		}
		r.edit.Original = append(r.edit.Original, snapshot)
	}
	r.data = append(r.data, values[:len(r.columns):len(r.columns)])
}

// 手写 SQL 的缓存从第 0 行开始，结构树预览只持有当前页。
func (r *result) localStart(offset int) int {
	if r.previewSQL != "" {
		return 0
	}
	return offset
}

// pageRowIDs follows display order, including inserts attached to this page.
func (r *result) pageRowIDs(start, size int) []int {
	local := r.localStart(start)
	count := min(size, len(r.data)-local)
	ids := make([]int, count)
	for i := range ids {
		ids[i] = local + i
	}
	if r.edit != nil {
		for _, c := range r.edit.Changes {
			if c.Row < 0 && c.Anchor >= start && c.Anchor-start < size {
				ids = append(ids, c.Row)
			}
		}
	}
	return ids
}

func (r *result) cellValue(row, col int) string {
	if r.edit != nil {
		if change := r.edit.ByRow[row]; change != nil {
			if v, ok := change.Values[r.edit.Fields[col]]; ok {
				return cellText(v)
			}
		}
	}
	if row < 0 {
		return ""
	}
	return cellText(r.data[row][col])
}

func cellText(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return fmt.Sprintf("X'%X'", v)
	default:
		return fmt.Sprint(v)
	}
}

func displayText(value string) string {
	quoted := strconv.QuoteToGraphic(value)
	return quoted[1 : len(quoted)-1]
}
