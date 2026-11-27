package main

import (
	"context"
	"path/filepath"
	"testing"

	"nvim_sql/internal/db/sqlite"
)

func openTestDB(t *testing.T, path string) *sqlite.Conn {
	t.Helper()
	conn, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func ddlTestConn(t *testing.T) *sqlite.Conn {
	t.Helper()
	return openTestDB(t, filepath.Join(t.TempDir(), "ddl.db"))
}

// sqlConn exposes the workbench's SQLite session for test setup and checks.
func sqlConn(w *workbench) *sqlite.Conn { return w.conn.(*sqlite.Conn) }

func execRowsSQL(t *testing.T, conn *sqlite.Conn, query string) {
	t.Helper()
	if _, err := conn.ExecContext(context.Background(), query); err != nil {
		t.Fatal(query, err)
	}
}

func checkScalar(t *testing.T, conn *sqlite.Conn, query, want string) {
	t.Helper()
	var got string
	if err := conn.QueryRowContext(context.Background(), query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s = %q, want %q: %v", query, got, want, err)
	}
}
