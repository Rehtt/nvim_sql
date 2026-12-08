package sqlite

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func openTestDB(t *testing.T, path string) *Conn {
	t.Helper()
	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func ddlTestConn(t *testing.T) *Conn {
	t.Helper()
	return openTestDB(t, filepath.Join(t.TempDir(), "ddl.db"))
}

// testResult reads cursor pages the way the workbench does.
type testResult struct {
	rows    db.Cursor
	columns []string
	data    [][]string
	edit    *db.RowDraft
}

func startQuery(c *Conn, query string) (*testResult, error) {
	rows, draft, err := c.QueryEditable(context.Background(), query)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		if rows, err = c.Query(context.Background(), query); err != nil {
			return nil, err
		}
	}
	return &testResult{rows: rows, columns: rows.Columns(), edit: draft}, nil
}

func (r *testResult) close() {
	if r != nil && r.rows != nil {
		r.rows.Close()
		r.rows = nil
	}
}

func (r *testResult) readPage(start, size int) error {
	for r.rows != nil && len(r.data)-start <= size {
		values, err := db.Next(context.Background(), r.rows)
		if err != nil {
			r.close()
			if err == io.EOF {
				return nil
			}
			return err
		}
		if r.edit != nil {
			snapshot := make([]any, len(r.edit.SnapshotFields))
			for i, field := range r.edit.SnapshotFields {
				snapshot[i] = values[field]
			}
			r.edit.Original = append(r.edit.Original, snapshot)
		}
		cells := make([]string, len(r.columns))
		for i := range cells {
			if b, ok := values[i].([]byte); ok {
				cells[i] = fmt.Sprintf("X'%X'", b)
			} else if values[i] == nil {
				cells[i] = "NULL"
			} else {
				cells[i] = fmt.Sprint(values[i])
			}
		}
		r.data = append(r.data, cells)
	}
	return nil
}

func execRowsSQL(t *testing.T, c *Conn, query string) {
	t.Helper()
	if _, err := c.ExecContext(context.Background(), query); err != nil {
		t.Fatal(query, err)
	}
}

func editableResult(t *testing.T, c *Conn, query string, size int) *testResult {
	t.Helper()
	r, err := startQuery(c, query)
	if err != nil {
		t.Fatal(query, err)
	}
	t.Cleanup(r.close)
	if err := r.readPage(0, size); err != nil || r.edit == nil {
		t.Fatalf("editable %s: %v, %v", query, r.edit, err)
	}
	return r
}

func checkScalar(t *testing.T, c *Conn, query, want string) {
	t.Helper()
	var got string
	if err := c.QueryRowContext(context.Background(), query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s = %q, want %q: %v", query, got, want, err)
	}
}
