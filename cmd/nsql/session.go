package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"strconv"
	"strings"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

// SQLite prepares no statement for input containing only comments or separators.
func hasStatement(query string) bool {
	for {
		query = strings.TrimLeft(query, " \t\n\r\f;\uFEFF")
		switch {
		case strings.HasPrefix(query, "--"):
			_, query, _ = strings.Cut(query, "\n")
		case strings.HasPrefix(query, "/*"):
			_, query, _ = strings.Cut(query[2:], "*/")
		default:
			return query != ""
		}
	}
}

type result struct {
	rows      rowCursor
	columns   []string
	data      [][]string
	query     string
	truncated bool
	edit      *rowDraft
}

type rowCursor interface {
	read() ([]any, error)
	Close() error
}

type queryCursor struct {
	*sql.Rows
	targets []any
}

func (c *queryCursor) read() ([]any, error) {
	if !c.Next() {
		if err := c.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	row := make([]any, len(c.targets))
	for i := range row {
		c.targets[i] = &row[i]
	}
	return row, c.Scan(c.targets...)
}

func startQuery(conn *sql.Conn, query string) (*result, error) {
	if strings.IndexByte(query, 0) >= 0 {
		return nil, fmt.Errorf("SQL 不能包含 NUL 字符")
	}
	if !hasStatement(query) {
		return nil, nil
	}
	if r, err := startEditable(conn, query); r != nil || err != nil {
		return r, err
	}
	rows, err := conn.QueryContext(context.Background(), query)
	if err != nil {
		// The driver checks the SQLite prepare tail before stepping the statement.
		if err.Error() == "sqlite3: multiple statements" {
			return nil, fmt.Errorf("每次只能执行一条 SQL，请选中一条再执行")
		}
		return nil, err
	}
	columns, err := rows.Columns()
	if err != nil {
		rows.Close()
		return nil, err
	}
	return &result{rows: &queryCursor{rows, make([]any, len(columns))}, columns: columns, query: query}, nil
}

func (r *result) close() {
	if r != nil && r.rows != nil {
		r.rows.Close()
		r.rows = nil
	}
}

// Keep one lookahead row so an exact multiple has no empty final page.
func (r *result) readPage(start, size int) error {
	for r.rows != nil && len(r.data)-start <= size {
		values, err := r.rows.read()
		if err != nil {
			r.close()
			if err == io.EOF {
				return nil
			}
			return err
		}
		if r.edit != nil {
			snapshot := make([]any, len(r.edit.snapshotFields))
			for i, field := range r.edit.snapshotFields {
				snapshot[i] = values[field]
			}
			r.edit.original = append(r.edit.original, snapshot)
		}
		cells := make([]string, len(r.columns))
		for i := range cells {
			cells[i] = cellText(values[i])
		}
		r.data = append(r.data, cells)
	}
	return nil
}

// pageRowIDs follows display order, including inserts attached to this page.
func (r *result) pageRowIDs(start, size int) []int {
	count := min(size, len(r.data)-start)
	ids := make([]int, count)
	for i := range ids {
		ids[i] = start + i
	}
	if r.edit != nil {
		for _, c := range r.edit.changes {
			if c.row < 0 && c.anchor >= start && c.anchor-start < size {
				ids = append(ids, c.row)
			}
		}
	}
	return ids
}

func (r *result) cellValue(row, col int) string {
	if r.edit != nil {
		if change := r.edit.byRow[row]; change != nil {
			if v, ok := change.values[r.edit.fields[col]]; ok {
				return cellText(v)
			}
		}
	}
	if row < 0 {
		return ""
	}
	return r.data[row][col]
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
