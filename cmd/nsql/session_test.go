package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	sqlite "github.com/ncruces/go-sqlite3"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestDatabasePath(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "demo one.nsql")
	for _, tc := range []struct{ yaml, want string }{
		{"driver: sqlite\npath: 'demo one.db'\n", filepath.Join(dir, "demo one.db")},
		{"driver: sqlite\npath: " + filepath.Join(dir, "abs.db"), filepath.Join(dir, "abs.db")},
		{"driver: sqlite\npath: a\n---\npath: b", ""},
		{"driver: sqlite\npath: a\npage_size: 0", ""}, {"driver: sqlite\npath: a\npage_size: 1.5", ""}, {"driver: sqlite\npath: a\npage_size: null", ""},
		{"", ""}, {"driver: [", ""}, {"driver: sqlite", ""}, {"driver: mysql\npath: a", ""}, {"driver: oracle\npath: a", ""},
	} {
		if err := os.WriteFile(config, []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := readConfig(config)
		path := cfg.Path
		if err != nil {
			path = ""
		}
		if path != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%q: got (%q, %v)", tc.yaml, path, err)
		}
	}
}

func TestPostgresConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pg.nsql")
	for _, tc := range []struct {
		yaml string
		want config
	}{
		{"driver: postgres\nuser: u\ndatabase: app\n", config{Driver: "postgres", Host: "127.0.0.1", Port: 5432, User: "u", Database: "app", Schema: "public", PageSize: defaultPageSize}},
		{"driver: postgres\nhost: db\nport: 15432\nuser: u\npassword_env: PW\ndatabase: d\nschema: sales\n", config{Driver: "postgres", Host: "db", Port: 15432, User: "u", PasswordEnv: "PW", Database: "d", Schema: "sales", PageSize: defaultPageSize}},
		{"driver: postgres\nuser: u\n", config{}},
		{"driver: postgres\nuser: u\ndatabase: d\npath: x.db\n", config{}},
		{"driver: mysql\nuser: u\ndatabase: d\nschema: s\n", config{}},
	} {
		if err := os.WriteFile(file, []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := readConfig(file)
		if tc.want.Driver == "" {
			if err == nil {
				t.Errorf("%q: expected error", tc.yaml)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(cfg, tc.want) {
			t.Errorf("%q: got %+v, %v", tc.yaml, cfg, err)
		}
	}
	if got := (config{Driver: "postgres", User: "u", Host: "h", Port: 5432, Database: "d", Schema: "s"}).target(); got != "u@h:5432/d/s" {
		t.Errorf("target %q", got)
	}
	os.Unsetenv("NSQL_MISSING_PW")
	if _, err := openConn(config{Driver: "postgres", PasswordEnv: "NSQL_MISSING_PW"}); err == nil || !strings.Contains(err.Error(), "NSQL_MISSING_PW") {
		t.Fatalf("expected missing env error, got %v", err)
	}
}

func TestMySQLConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "my.nsql")
	for _, tc := range []struct {
		yaml string
		want config
	}{
		{"driver: mysql\nuser: root\ndatabase: app\n", config{Driver: "mysql", Host: "127.0.0.1", Port: 3306, User: "root", Database: "app", PageSize: defaultPageSize}},
		{"driver: mysql\nhost: db\nport: 13306\nuser: u\npassword_env: PW\ndatabase: d\npage_size: 5\n", config{Driver: "mysql", Host: "db", Port: 13306, User: "u", PasswordEnv: "PW", Database: "d", PageSize: 5}},
		{"driver: mysql\nuser: u\n", config{}},
		{"driver: mysql\nuser: u\ndatabase: d\nport: '3306'\n", config{}},
		{"driver: mysql\nuser: u\ndatabase: d\nport: 70000\n", config{}},
		{"driver: mysql\nuser: u\ndatabase: d\npassword: a\npassword_env: B\n", config{}},
	} {
		if err := os.WriteFile(file, []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := readConfig(file)
		if tc.want.Driver == "" {
			if err == nil {
				t.Errorf("%q: expected error", tc.yaml)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(cfg, tc.want) {
			t.Errorf("%q: got %+v, %v", tc.yaml, cfg, err)
		}
	}
	t.Setenv("NSQL_MISSING_PW", "")
	os.Unsetenv("NSQL_MISSING_PW")
	if _, err := openConn(config{Driver: "mysql", PasswordEnv: "NSQL_MISSING_PW"}); err == nil || !strings.Contains(err.Error(), "NSQL_MISSING_PW") {
		t.Fatalf("expected missing env error, got %v", err)
	}
}

func TestSQLiteFileIsOpenedAsDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "demo one.sqlite3")
	if err := os.WriteFile(file, []byte("driver: sqlite\npath: missing/other.db\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := openFile(file); !errors.Is(err, sqlite.NOTADB) {
		t.Fatalf("expected SQLite to reject a text file as a database, got %v", err)
	}
}

func TestExecuteSession(t *testing.T) {
	conn := openTestDB(t, filepath.Join(t.TempDir(), "demo.db"))

	for _, query := range []string{";", "-- a comment", "/* one */; /* two */"} {
		if r, err := startQuery(context.Background(), conn, query); err != nil || r != nil {
			t.Fatalf("%s: %v, %v", query, r, err)
		}
	}
	for _, tc := range []struct {
		query   string
		columns []string
		rows    [][]string
	}{
		{"CREATE TABLE users (name TEXT)", nil, nil},
		{"INSERT INTO users VALUES ('Ada') RETURNING name", []string{"name"}, [][]string{{"Ada"}}},
		{"SELECT count(*) AS n FROM users", []string{"n"}, [][]string{{"1"}}},
		{"SELECT name FROM users WHERE 0", []string{"name"}, nil},
		{"SELECT NULL AS a, '' AS b", []string{"a", "b"}, [][]string{{"NULL", ""}}},
		{"BEGIN", nil, nil}, {"DELETE FROM users", nil, nil}, {"ROLLBACK", nil, nil},
		{"SELECT name FROM users", []string{"name"}, [][]string{{"Ada"}}},
	} {
		r, err := startQuery(context.Background(), conn, tc.query)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.readPage(context.Background(), 0, 100); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(r.columns, tc.columns) || !reflect.DeepEqual(resultText(r), tc.rows) {
			t.Fatalf("%s: %v %v", tc.query, r.columns, resultText(r))
		}
	}
	if _, err := startQuery(context.Background(), conn, "invalid query"); err == nil {
		t.Fatal("expected SQL error")
	}
}

func TestPagedReturning(t *testing.T) {
	conn := openTestDB(t, ":memory:")
	if _, err := conn.ExecContext(context.Background(), "CREATE TABLE demo(n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	r, err := startQuery(context.Background(), conn, "WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<205) INSERT INTO demo SELECT n FROM seq RETURNING n")
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	for _, step := range []struct{ start, size, cached int }{{0, 100, 101}, {100, 100, 201}, {0, 100, 201}, {0, 25, 201}, {200, 100, 205}} {
		if err := r.readPage(context.Background(), step.start, step.size); err != nil || len(r.data) != step.cached {
			t.Fatalf("step %+v: %d rows, %v", step, len(r.data), err)
		}
	}
	for i, row := range r.data {
		if cellText(row[0]) != fmt.Sprint(i+1) {
			t.Fatalf("row %d: %v", i, row)
		}
	}
	var count int
	if err := conn.QueryRowContext(context.Background(), "SELECT count(*) FROM demo").Scan(&count); err != nil || count != 205 || r.rows != nil {
		t.Fatal(err, count)
	}
	for _, size := range []int{0, 100} {
		r, err := startQuery(context.Background(), conn, fmt.Sprintf("SELECT n FROM demo LIMIT %d", size))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.readPage(context.Background(), 0, 100); err != nil || len(r.columns) != 1 || len(r.data) != size || r.rows != nil {
			t.Fatal(err, size)
		}
	}
}

func TestSavePageSize(t *testing.T) {
	f := filepath.Join(t.TempDir(), "sample.nsql")
	data := "driver: sqlite\npath: demo.db\npage_size: 100 # rows\ncustom: keep\n"
	if err := os.WriteFile(f, []byte(data), 0640); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := readConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePageSize(f, cfg, 25); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f)
	if err != nil || string(b) != strings.Replace(data, "100", "25", 1) {
		t.Fatalf("%s: %v", b, err)
	}
	if err := savePageSize(f, cfg, 50); err == nil {
		t.Fatal("expected conflict")
	}
	cfg, _, err = readConfig(f)
	if err != nil || cfg.PageSize != 25 {
		t.Fatal(cfg, err)
	}
	if err := os.Chmod(f, 0440); err != nil {
		t.Fatal(err)
	}
	if err := savePageSize(f, cfg, 10); err == nil {
		t.Fatal("expected read-only error")
	}
}

func TestSchemaRefreshAndPreview(t *testing.T) {
	conn := openTestDB(t, ":memory:")
	w := newTestWorkbench(conn, "", config{PageSize: 100})
	if err := w.refresh(true); err != nil {
		t.Fatal(err)
	}
	defer func() { w.result.close() }()
	w.submit(`CREATE TABLE "select ""name" ("some id" INTEGER)`)
	node := w.tree.GetCurrentNode()
	obj, ok := node.GetReference().(db.Relation)
	if !ok || obj.Name != `select "name` {
		t.Fatal(node.GetText())
	}
	w.expand(node)
	if len(node.GetChildren()) != 1 || node.GetChildren()[0].GetText() != "some id  INTEGER" {
		t.Fatal(node.GetChildren())
	}
	w.submit(`INSERT INTO "select ""name" VALUES(42)`)
	w.submit(`CREATE TEMP TABLE "select ""name" (other TEXT)`)
	w.previewNode(node)
	if w.result == nil || w.result.cellValue(0, 0) != "42" {
		t.Fatal("wrong preview")
	}
	w.submit("BEGIN")
	w.submit(`CREATE VIEW "view name" AS SELECT * FROM main."select ""name"`)
	groups := w.tree.GetRoot().GetChildren()
	views := groups[1].GetChildren()
	if len(views) != 1 {
		t.Fatal(views)
	}
	w.expand(views[0])
	if views[0].GetChildren()[0].GetText() != "some id  INTEGER" {
		t.Fatal(views[0].GetChildren())
	}
	w.previewNode(views[0])
	if w.result.cellValue(0, 0) != "42" {
		t.Fatal("wrong view preview")
	}
	w.submit("ROLLBACK")
	if len(w.tree.GetRoot().GetChildren()[1].GetChildren()) != 0 {
		t.Fatal("stale view")
	}
}
