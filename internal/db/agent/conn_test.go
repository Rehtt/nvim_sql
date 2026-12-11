package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/internal/db/sqlite"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

type agentPipes struct {
	input  *io.PipeWriter
	output *io.PipeReader
	abort  *io.PipeWriter
	done   chan struct{}
	err    error
}

func servePipes(t *testing.T, open nsqlagent.OpenFunc) *agentPipes {
	t.Helper()
	requests, input := io.Pipe()
	output, responses := io.Pipe()
	pipes := &agentPipes{input: input, output: output, abort: responses, done: make(chan struct{})}
	go func() {
		pipes.err = nsqlagent.Serve(context.Background(), requests, responses, open)
		close(pipes.done)
	}()
	t.Cleanup(func() {
		_ = input.Close()
		_ = output.Close()
		await(t, pipes.done)
	})
	return pipes
}

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("等待 agent 超时")
		var zero T
		return zero
	}
}

func testSQLite(t *testing.T) *sqlite.Conn {
	t.Helper()
	conn, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func dialPipes(t *testing.T, pipes *agentPipes, opts Options) db.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := openPipes(ctx, pipes.output, pipes.input, opts)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func testConn(t *testing.T, backend db.Conn) db.Conn {
	t.Helper()
	pipes := servePipes(t, func(context.Context, nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		return backend, nil
	})
	conn := dialPipes(t, pipes, Options{})
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return conn
}

func query(t *testing.T, conn db.Conn, sql string) db.Cursor {
	t.Helper()
	cursor, err := conn.Query(t.Context(), sql)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cursor.Close() })
	return cursor
}

func execSQL(t *testing.T, conn db.Conn, sql string) {
	t.Helper()
	cursor := query(t, conn, sql)
	if got := cursor.Columns(); len(got) != 0 {
		t.Fatalf("无结果语句返回了结果列 %v", got)
	}
	if err := cursor.Fetch(t.Context(), func(row []any) bool {
		t.Errorf("无结果语句返回了行 %v", row)
		return false
	}); err != io.EOF {
		t.Fatalf("执行 %q: %v", sql, err)
	}
	if err := cursor.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteMetadata(t *testing.T) {
	backend := testSQLite(t)
	configDir := t.TempDir()
	pipes := servePipes(t, func(_ context.Context, p nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		if p.ConfigDir != configDir || p.Options["name"] != "测试" || p.Options["number"] != json.Number("9223372036854775807") {
			return nil, fmt.Errorf("意外的初始化参数 %#v", p)
		}
		return backend, nil
	})
	conn := dialPipes(t, pipes, Options{
		ConfigDir: configDir, Options: map[string]any{"name": "测试", "number": int64(9223372036854775807)},
	})
	t.Cleanup(func() { _ = conn.Close() })
	if conn.Name() != "SQLite" || conn.Dialect() != db.DialectSQLite || conn.Schema() != "main" {
		t.Fatalf("连接信息错误 %s %v %s", conn.Name(), conn.Dialect(), conn.Schema())
	}
	before, err := conn.SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, conn, `CREATE TABLE parent (id INTEGER PRIMARY KEY)`)
	ddl := `CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER, doubled INTEGER GENERATED ALWAYS AS (id * 2), FOREIGN KEY (parent_id) REFERENCES parent (id))`
	execSQL(t, conn, ddl)
	execSQL(t, conn, `CREATE VIEW child_ids AS SELECT id FROM child`)
	if after, err := conn.SchemaVersion(); err != nil || after == before {
		t.Fatalf("建表后版本为 %d，原版本 %d，错误 %v", after, before, err)
	}

	child := db.Relation{Name: "child", Kind: "table"}
	wantRelations := []db.Relation{child, {Name: "child_ids", Kind: "view"}, {Name: "parent", Kind: "table"}}
	if got, err := conn.Relations(); err != nil || !slices.Equal(got, wantRelations) {
		t.Fatalf("Relations 返回 %v，错误 %v", got, err)
	}
	wantColumns := []db.Column{
		{Name: "id", Decl: "INTEGER"}, {Name: "parent_id", Decl: "INTEGER"},
		{Name: "doubled", Decl: "INTEGER", Generated: true},
	}
	if got, err := conn.Columns("child"); err != nil || !slices.Equal(got, wantColumns) {
		t.Fatalf("Columns 返回 %v，错误 %v", got, err)
	}
	wantFKs := []db.ForeignKey{{Columns: []string{"parent_id"}, RefTable: "parent", RefColumns: []string{"id"}}}
	if got, err := conn.ForeignKeys("child"); err != nil || !reflect.DeepEqual(got, wantFKs) {
		t.Fatalf("ForeignKeys 返回 %v，错误 %v", got, err)
	}
	if got, err := conn.PreviewQuery(t.Context(), child); err != nil || got != `SELECT * FROM main."child" ORDER BY "id"` {
		t.Fatalf("PreviewQuery 返回 %q，错误 %v", got, err)
	}
	if got := conn.QuoteIdent(`A"b`); got != `"A""b"` {
		t.Fatalf("QuoteIdent 返回 %q", got)
	}
	if got := conn.IdentKey("ChIlD"); got != "child" {
		t.Fatalf("IdentKey 返回 %q", got)
	}
	reader, ok := conn.(db.DDLReader)
	if !ok {
		t.Fatal("SQLite 的 DDLReader 能力未暴露")
	}
	if got, err := reader.DDL(t.Context(), child); err != nil || got != ddl+";" {
		t.Fatalf("DDL 返回 %q，错误 %v", got, err)
	}
	const badSQL = "SELECT * FROM missing_table"
	_, wantErr := backend.Query(t.Context(), badSQL)
	if _, got := conn.Query(t.Context(), badSQL); got == nil || wantErr == nil || got.Error() != wantErr.Error() {
		t.Fatalf("SQL 错误为 %v，预期 %v", got, wantErr)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	await(t, pipes.done)
	if pipes.err != nil {
		t.Fatal(pipes.err)
	}
	if got := conn.IdentKey("ChIlD"); got != "child" {
		t.Fatalf("关闭后未保留已缓存的比较键: %q", got)
	}
}

func TestSQLiteBatchedFetch(t *testing.T) {
	conn := testConn(t, testSQLite(t))
	cursor := query(t, conn, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<600) SELECT x FROM n`)
	if got := cursor.Columns(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("结果列为 %v", got)
	}
	var count int64
	yield := func(row []any) bool {
		count++
		if len(row) != 1 || row[0] != count {
			t.Fatalf("第 %d 行为 %#v", count, row)
		}
		return count != 13 && count != 270
	}
	for _, page := range []int64{13, 270} {
		if err := cursor.Fetch(t.Context(), yield); err != nil || count != page {
			t.Fatalf("在第 %d 行暂停，预期 %d，错误 %v", count, page, err)
		}
	}
	if err := cursor.Fetch(t.Context(), yield); err != io.EOF || count != 600 {
		t.Fatalf("读完 %d 行，错误 %v", count, err)
	}
	if err := cursor.Fetch(t.Context(), yield); err != io.EOF || count != 600 {
		t.Fatalf("读完后再次 Fetch 得到 %d 行，错误 %v", count, err)
	}
	if err := cursor.Close(); err != nil {
		t.Fatal(err)
	}
	cursor = query(t, conn, "SELECT 1")
	if err := cursor.Fetch(t.Context(), func([]any) bool {
		if err := cursor.Close(); err != nil {
			t.Fatal(err)
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteLargeMessage(t *testing.T) {
	conn := testConn(t, testSQLite(t))
	value := strings.Repeat("ABCDEFGHIJ\n", 100_000)
	cursor := query(t, conn, "SELECT '"+value+"' AS payload")
	row, err := db.Next(t.Context(), cursor)
	if err != nil || len(row) != 1 || row[0] != value {
		t.Fatalf("大消息未能完整往返，结果列数 %d，错误 %v", len(row), err)
	}
}

func TestSQLiteFetchErrorAfterRows(t *testing.T) {
	conn := testConn(t, testSQLite(t))
	cursor := query(t, conn, `WITH n(x) AS (VALUES (1), (2)) SELECT CASE x WHEN 1 THEN x ELSE abs(-9223372036854775808) END FROM n`)
	var rows []any
	err := cursor.Fetch(t.Context(), func(row []any) bool {
		rows = append(rows, row[0])
		return true
	})
	if !reflect.DeepEqual(rows, []any{int64(1)}) || err == nil || !strings.Contains(err.Error(), "integer overflow") {
		t.Fatalf("部分结果为 %v，错误 %v", rows, err)
	}
}

func TestCapabilities(t *testing.T) {
	for _, test := range []struct {
		name             string
		row, schema, ddl bool
	}{
		{name: "SQLite", row: true, schema: true, ddl: true},
		{name: "Conn"},
		{name: "RowEditor", row: true},
		{name: "DDLReader", ddl: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sqlite := testSQLite(t)
			var backend db.Conn
			switch test.name {
			case "SQLite":
				backend = sqlite
			case "Conn":
				backend = struct{ db.Conn }{sqlite}
			case "RowEditor":
				backend = struct {
					db.Conn
					db.RowEditor
				}{sqlite, sqlite}
			case "DDLReader":
				backend = struct {
					db.Conn
					db.DDLReader
				}{sqlite, sqlite}
			}
			conn := testConn(t, backend)
			_, canReadDDL := conn.(db.DDLReader)
			_, canEditRows := conn.(db.RowEditor)
			_, canEditSchema := conn.(db.SchemaEditor)
			if canReadDDL != test.ddl || canEditRows != test.row || canEditSchema != test.schema {
				t.Fatalf("意外的能力组合 ddl=%t rows=%t schema=%t", canReadDDL, canEditRows, canEditSchema)
			}
		})
	}
}

type observedFetchConn struct {
	db.Conn
	sql      string
	started  chan struct{}
	finished chan error
	release  <-chan struct{}
}

func (c observedFetchConn) Query(ctx context.Context, sql string) (db.Cursor, error) {
	cursor, err := c.Conn.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	if c.sql != "" && sql != c.sql {
		return cursor, nil
	}
	return observedFetch{Cursor: cursor, started: c.started, finished: c.finished, release: c.release}, nil
}

type observedFetch struct {
	db.Cursor
	started  chan struct{}
	finished chan error
	release  <-chan struct{}
}

func (c observedFetch) Fetch(ctx context.Context, yield func([]any) bool) error {
	if c.started != nil {
		close(c.started)
	}
	if c.release != nil {
		select {
		case <-c.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	err := c.Cursor.Fetch(ctx, yield)
	if c.finished != nil {
		c.finished <- err
	}
	return err
}

func TestSQLiteCancelFetch(t *testing.T) {
	started, finished := make(chan struct{}), make(chan error, 1)
	backend := testSQLite(t)
	const slowSQL = `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT count(*) FROM n`
	conn := testConn(t, observedFetchConn{
		Conn: backend, sql: slowSQL, started: started, finished: finished,
	})
	cursor := query(t, conn, slowSQL)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fetchErr := make(chan error, 1)
	go func() { fetchErr <- cursor.Fetch(ctx, func([]any) bool { return true }) }()
	await(t, started)
	select {
	case err := <-finished:
		t.Fatalf("长查询在取消前结束: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	cancel()
	if err := await(t, fetchErr); err != context.Canceled {
		t.Fatalf("客户端 Fetch 返回 %v", err)
	}
	if err := await(t, finished); !errors.Is(err, context.Canceled) {
		t.Fatalf("SQLite Fetch 返回 %v", err)
	}
	if err := cursor.Close(); err != nil {
		t.Fatal(err)
	}
	cursor = query(t, conn, "SELECT 42")
	row, err := db.Next(t.Context(), cursor)
	if err != nil || !reflect.DeepEqual(row, []any{int64(42)}) {
		t.Fatalf("取消后查询返回 %v，错误 %v", row, err)
	}
}

func TestRelationsDuringFetch(t *testing.T) {
	backend := testSQLite(t)
	if _, err := backend.ExecContext(t.Context(), "CREATE TABLE sample (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	conn := testConn(t, observedFetchConn{Conn: backend, started: started, release: release})
	cursor := query(t, conn, "SELECT 1")
	fetchErr := make(chan error, 1)
	go func() { fetchErr <- cursor.Fetch(t.Context(), func([]any) bool { return true }) }()
	await(t, started)
	relationsErr := make(chan error, 1)
	go func() {
		relations, err := conn.Relations()
		if err == nil && !slices.Equal(relations, []db.Relation{{Name: "sample", Kind: "table"}}) {
			err = fmt.Errorf("意外的关系清单 %v", relations)
		}
		relationsErr <- err
	}()
	if err := await(t, relationsErr); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := await(t, fetchErr); err != io.EOF {
		t.Fatal(err)
	}
}
