package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/internal/db/mysql"
	"github.com/Rehtt/nvim_sql/internal/db/postgres"
	"github.com/Rehtt/nvim_sql/internal/db/sqlite"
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

// mysqlTestConn 连接 NSQL_TEST_MYSQL 指向的服务并新建临时库，未设置时跳过。
// 用法见 internal/db/mysql/mysql_test.go。
func mysqlTestConn(t *testing.T) (*mysql.Conn, string) {
	t.Helper()
	target := os.Getenv("NSQL_TEST_MYSQL")
	if target == "" {
		t.Skip("未设置 NSQL_TEST_MYSQL")
	}
	cred, addr, _ := strings.Cut(target, "@")
	user, password, _ := strings.Cut(cred, ":")
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	opts := mysql.Options{Host: host, Port: port, User: user, Password: password, Database: "mysql"}
	admin, err := mysql.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Database = fmt.Sprintf("nsql_test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(context.Background(), "CREATE DATABASE "+admin.QuoteIdent(opts.Database)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.ExecContext(context.Background(), "DROP DATABASE "+admin.QuoteIdent(opts.Database))
		admin.Close()
	})
	conn, err := mysql.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, opts.Database
}

// postgresTestConn 连接 NSQL_TEST_POSTGRES 指向的服务并新建临时库，未设置时跳过。
// 用法见 internal/db/postgres/postgres_test.go。
func postgresTestConn(t *testing.T) *postgres.Conn {
	t.Helper()
	target := os.Getenv("NSQL_TEST_POSTGRES")
	if target == "" {
		t.Skip("未设置 NSQL_TEST_POSTGRES")
	}
	cred, addr, _ := strings.Cut(target, "@")
	user, password, _ := strings.Cut(cred, ":")
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	opts := postgres.Options{Host: host, Port: port, User: user, Password: password, Database: "postgres", Schema: "public"}
	admin, err := postgres.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Database = fmt.Sprintf("nsql_test_%d", time.Now().UnixNano())
	if cur, err := admin.Query(context.Background(), "CREATE DATABASE "+admin.QuoteIdent(opts.Database)); err != nil {
		t.Fatal(err)
	} else {
		cur.Close()
	}
	conn, err := postgres.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		if cur, err := admin.Query(context.Background(), "DROP DATABASE "+admin.QuoteIdent(opts.Database)+" WITH (FORCE)"); err == nil {
			cur.Close()
		}
		admin.Close()
	})
	return conn
}

// resultText returns the cached rows as displayed text.
func resultText(r *result) [][]string {
	if len(r.data) == 0 {
		return nil
	}
	rows := make([][]string, len(r.data))
	for i := range rows {
		rows[i] = make([]string, len(r.columns))
		for j := range rows[i] {
			rows[i][j] = r.cellValue(i, j)
		}
	}
	return rows
}

func newTestWorkbench(conn db.Conn, file string, cfg config) *workbench {
	w := newWorkbench(conn, file, cfg)
	w.inlineOperations = true
	return w
}
