package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"nvim_sql/internal/db"
)

// 集成测试需要一个 PostgreSQL 服务，例如：
//
//	podman run -d --name nsql-pg -e POSTGRES_PASSWORD=nsqltest -p 127.0.0.1:15432:5432 docker.io/library/postgres:17
//	NSQL_TEST_POSTGRES='postgres:nsqltest@127.0.0.1:15432' go test ./internal/db/postgres
//
// 每个测试新建并在结束时删除自己的数据库。
func testConn(t *testing.T) *Conn { return testConnSchema(t, "public") }

func testConnSchema(t *testing.T, schema string) *Conn {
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
	opts := Options{Host: host, Port: port, User: user, Password: password, Database: "postgres", Schema: "public"}
	admin, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Database = fmt.Sprintf("nsql_test_%d", time.Now().UnixNano())
	opts.Schema = schema
	exec(t, admin, "CREATE DATABASE "+quoteName(opts.Database))
	conn, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		admin.exec("DROP DATABASE " + quoteName(opts.Database) + " WITH (FORCE)")
		admin.Close()
	})
	return conn
}

func exec(t *testing.T, c *Conn, queries ...string) {
	t.Helper()
	for _, q := range queries {
		if err := c.exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func readAll(t *testing.T, cur db.Cursor) [][]any {
	t.Helper()
	defer cur.Close()
	var rows [][]any
	for {
		row, err := db.Next(context.Background(), cur)
		if err == io.EOF {
			return rows
		}
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
}

func query(t *testing.T, c *Conn, q string) [][]any {
	t.Helper()
	cur, err := c.Query(context.Background(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return readAll(t, cur)
}

func TestQueryAndMetadata(t *testing.T) {
	c := testConn(t)
	exec(t, c,
		`CREATE TABLE users (id integer PRIMARY KEY, name varchar(20), score double precision, raw bytea, born date, big numeric, f real, ok boolean, "Mixed" text)`,
		`COMMENT ON COLUMN users.name IS '姓名'`,
		"CREATE VIEW v AS SELECT id FROM users",
		"CREATE SCHEMA other", "CREATE TABLE other.hidden (id int)",
		"INSERT INTO users VALUES (1, 'a', 1.5, '\\x00ff', '2020-01-02', 18446744073709551616, 0.1, true, 'm')")
	rels, err := c.Relations()
	if err != nil {
		t.Fatal(err)
	}
	if want := []db.Relation{{Name: "users", Kind: "table"}, {Name: "v", Kind: "view"}}; !reflect.DeepEqual(rels, want) {
		t.Fatalf("relations %v", rels)
	}
	cols, err := c.Columns("users")
	if err != nil || len(cols) != 9 || cols[1] != (db.Column{Name: "name", Decl: "character varying(20)", Comment: "姓名"}) {
		t.Fatalf("columns %v %v", cols, err)
	}
	got := query(t, c, "SELECT * FROM users")
	want := []any{int64(1), "a", 1.5, []byte{0, 0xff}, "2020-01-02", "18446744073709551616", 0.1, "t", "m"}
	if !reflect.DeepEqual(got, [][]any{want}) {
		t.Fatalf("row %#v", got)
	}
	// 不带限定的名字按配置的 schema 解析。
	if rows := query(t, c, "SELECT current_schema()"); rows[0][0] != "public" {
		t.Fatalf("current_schema %v", rows)
	}
	cur, err := c.Query(context.Background(), "UPDATE users SET name = 'b'")
	if err != nil || len(cur.Columns()) != 0 {
		t.Fatalf("update %v", err)
	}
	cur.Close()
	if _, err := c.Query(context.Background(), "SELECT nope FROM users"); err == nil {
		t.Fatal("expected error")
	}
	// 错误之后会话仍可使用；函数体中的美元引号原样发送。
	query(t, c, "SELECT $$a;b$$")
	v1, _ := c.SchemaVersion()
	exec(t, c, "ALTER TABLE users ADD COLUMN extra int")
	if v2, _ := c.SchemaVersion(); v1 == v2 {
		t.Fatal("schema version did not change")
	}
}

// 分页游标打开时，结构树和补全仍能读取元数据。
func TestMetadataWhileCursorOpen(t *testing.T) {
	c := testConn(t)
	exec(t, c, "CREATE TABLE t (id int)", "INSERT INTO t VALUES (1), (2), (3)")
	cur, err := c.Query(context.Background(), "SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	if _, err := db.Next(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Relations(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SchemaVersion(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Next(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
}

func editable(t *testing.T, c *Conn, q string) (db.Cursor, *db.RowDraft) {
	t.Helper()
	cur, d, err := c.QueryEditable(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return cur, d
}

func loadDraft(t *testing.T, cur db.Cursor, d *db.RowDraft) [][]any {
	t.Helper()
	rows := readAll(t, cur)
	for _, row := range rows {
		snap := make([]any, len(d.SnapshotFields))
		for i, f := range d.SnapshotFields {
			snap[i] = row[f]
		}
		d.Original = append(d.Original, snap)
	}
	return rows
}

func TestRowEditing(t *testing.T) {
	c := testConn(t)
	exec(t, c,
		"CREATE TABLE items (id serial PRIMARY KEY, name varchar(20) NOT NULL, note text, raw bytea, g int GENERATED ALWAYS AS (length(name)) STORED)",
		"CREATE VIEW v AS SELECT * FROM items",
		"INSERT INTO items (name, note) VALUES ('a', 'x'), ('b', NULL), ('c', 'z')")

	for _, q := range []string{
		"SELECT count(*) FROM items", "SELECT DISTINCT name FROM items", "SELECT * FROM items JOIN items AS b ON true",
		"SELECT * FROM (SELECT * FROM items) AS s", "SELECT * FROM v", "SELECT * FROM ONLY items",
		"SELECT * FROM items WHERE id = (SELECT 1)", "SELECT * FROM items FOR UPDATE", "SELECT * FROM items UNION SELECT * FROM items",
		"SELECT * FROM items; SELECT 1", "SELECT string_agg(name, ',') FROM items", "SELECT * FROM other.items", "SELECT * FROM nothere",
	} {
		if cur, d := editable(t, c, q); cur != nil || d != nil {
			cur.Close()
			t.Errorf("%s should be read-only", q)
		}
	}

	// 缺少的基表列会补读，游标列数仍是原投影。
	cur, d := editable(t, c, `SELECT name AS n, upper(name) FROM public.items AS i WHERE i.note IS NOT NULL ORDER BY i.id`)
	if cur == nil {
		t.Fatal("expected editable")
	}
	if !reflect.DeepEqual(d.Fields, []int{1, -1}) || len(cur.Columns()) != 2 {
		t.Fatalf("fields %v columns %v", d.Fields, cur.Columns())
	}
	rows := loadDraft(t, cur, d)
	if len(rows) != 2 || rows[0][0] != "a" || rows[1][1] != "C" {
		t.Fatalf("rows %v", rows)
	}
	// id 没有投影，无法定位行。
	if err := d.Set(0, 0, "aa"); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("expected key error, got %v", err)
	}

	cur, d = editable(t, c, "SELECT * FROM items ORDER BY id")
	if cur == nil || len(cur.Columns()) != 5 {
		t.Fatalf("select * editable %v", cur)
	}
	loadDraft(t, cur, d)
	must(t, d.Set(0, 1, "aa"))
	must(t, d.Set(1, 2, "note"))
	must(t, d.Set(1, 3, []byte{1, 2}))
	must(t, d.ToggleDelete(2))
	d.Add(0, map[int]any{1: "new"})
	d.Add(0, map[int]any{1: "it's", 2: nil})
	batch := d.Batch()
	if sql := c.RowSQL(d, batch[0]); sql != `DELETE FROM "public"."items" WHERE "id" = 3;` {
		t.Fatalf("delete sql %s", sql)
	}
	if sql := c.RowSQL(d, batch[2]); sql != `UPDATE "public"."items" SET "note" = 'note', "raw" = '\x0102'::bytea WHERE "id" = 2;` {
		t.Fatalf("update sql %s", sql)
	}
	if err := c.ApplyRows(context.Background(), d, batch); err != nil {
		t.Fatal(err)
	}
	got := query(t, c, "SELECT id, name, note, raw FROM items ORDER BY id")
	want := [][]any{{int64(1), "aa", "x", nil}, {int64(2), "b", "note", []byte{1, 2}}, {int64(4), "new", nil, nil}, {int64(5), "it's", nil, nil}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after apply %v", got)
	}

	// 全部使用默认值的新增行。
	d.Discard()
	d.Add(0, map[int]any{})
	if sql := c.RowSQL(d, d.Batch()[0]); sql != `INSERT INTO "public"."items" DEFAULT VALUES;` {
		t.Fatalf("default insert %s", sql)
	}

	// 冲突时整批回滚。
	cur, d = editable(t, c, "SELECT * FROM items ORDER BY id")
	loadDraft(t, cur, d)
	must(t, d.Set(0, 1, "first"))
	must(t, d.Set(1, 1, "second"))
	exec(t, c, "UPDATE items SET name = 'other' WHERE id = 2")
	if err := c.ApplyRows(context.Background(), d, d.Batch()); err == nil || !strings.Contains(err.Error(), "name") {
		t.Fatalf("expected conflict, got %v", err)
	}
	if rows := query(t, c, "SELECT name FROM items WHERE id = 1"); rows[0][0] != "aa" {
		t.Fatalf("rollback failed %v", rows)
	}

	// 在用户事务中使用保存点，外层事务仍可回滚。
	exec(t, c, "BEGIN")
	cur, d = editable(t, c, "SELECT * FROM items ORDER BY id")
	loadDraft(t, cur, d)
	must(t, d.Set(0, 1, "in tx"))
	if err := c.ApplyRows(context.Background(), d, d.Batch()); err != nil {
		t.Fatal(err)
	}
	exec(t, c, "ROLLBACK")
	if rows := query(t, c, "SELECT name FROM items WHERE id = 1"); rows[0][0] != "aa" {
		t.Fatalf("outer rollback %v", rows)
	}

	// 事务已出错时拒绝应用；SET search_path 后不带限定的表名不再可编辑。
	exec(t, c, "CREATE SCHEMA other", "CREATE TABLE other.items (id int PRIMARY KEY)")
	exec(t, c, "SET search_path = other")
	if cur, _ := editable(t, c, "SELECT * FROM items"); cur != nil {
		cur.Close()
		t.Fatal("search_path changed, should be read-only")
	}
	exec(t, c, "SET search_path = public", "BEGIN")
	c.exec("SELECT nope")
	if err := c.ApplyRows(context.Background(), d, d.Batch()); err == nil || !strings.Contains(err.Error(), "ROLLBACK") {
		t.Fatalf("expected failed-transaction error, got %v", err)
	}
	exec(t, c, "ROLLBACK")
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSchemaEditing(t *testing.T) {
	c := testConn(t)
	create, err := c.CreateTableSQL("people", db.TableDef{Comment: "人员", Columns: []db.ColumnDef{
		{Name: "id", Decl: "integer", Primary: true, NotNull: true},
		{Name: "email", Decl: "text", Unique: true, Comment: "邮箱"},
		{Name: "age", Decl: "integer", DefaultKind: db.NumberDefault, Value: "18"},
		{Name: "tag", Decl: "varchar(10)", DefaultKind: db.TextDefault, Value: "it's"},
		{Name: "at", Decl: "timestamp with time zone", DefaultKind: db.TimestampDefault},
	}})
	if err != nil {
		t.Fatal(err)
	}
	must(t, c.ApplyDDL(context.Background(), []string{create}))
	exec(t, c, "CREATE TABLE s (id serial PRIMARY KEY, a int, b int, g int GENERATED ALWAYS AS (a + 1) STORED)")

	def, err := c.TableDef("people")
	if err != nil || def.Comment != "人员" || len(def.Columns) != 5 {
		t.Fatalf("table def %+v %v", def, err)
	}
	wantCols := []db.ColumnDef{
		{Name: "id", Decl: "integer", Primary: true, NotNull: true},
		{Name: "email", Decl: "text", Unique: true, Comment: "邮箱"},
		{Name: "age", Decl: "integer", DefaultKind: db.NumberDefault, Value: "18"},
		{Name: "tag", Decl: "character varying(10)", DefaultKind: db.TextDefault, Value: "it's"},
		{Name: "at", Decl: "timestamp with time zone", DefaultKind: db.TimestampDefault},
	}
	if !reflect.DeepEqual(def.Columns, wantCols) {
		t.Fatalf("columns %+v", def.Columns)
	}
	serial, err := c.TableDef("s")
	if err != nil || !serial.Columns[0].ReadOnly || serial.Columns[1].ReadOnly || !serial.Columns[3].ReadOnly {
		t.Fatalf("serial/generated should be read-only: %+v %v", serial.Columns, err)
	}

	// 改类型、默认值、约束、列名、注释和表名。
	draft := db.TableDef{Comment: "", Columns: append([]db.ColumnDef(nil), def.Columns...)}
	draft.Columns[1].Name, draft.Columns[1].Unique, draft.Columns[1].Comment = "mail", false, ""
	draft.Columns[2].Decl, draft.Columns[2].Value, draft.Columns[2].NotNull = "bigint", "21", true
	draft.Columns[3].DefaultKind = db.NoDefault
	draft.Columns = append(draft.Columns, db.ColumnDef{Name: "extra", Decl: "text", Unique: true, Comment: "新增"})
	stmts, err := c.AlterTableSQL("people", def, "persons", draft)
	if err != nil {
		t.Fatal(err)
	}
	must(t, c.ApplyDDL(context.Background(), stmts))
	got, err := c.TableDef("persons")
	if err != nil || got.Comment != "" {
		t.Fatalf("after alter %+v %v", got, err)
	}
	wantAfter := []db.ColumnDef{wantCols[0],
		{Name: "mail", Decl: "text"},
		{Name: "age", Decl: "bigint", NotNull: true, DefaultKind: db.NumberDefault, Value: "21"},
		{Name: "tag", Decl: "character varying(10)"}, wantCols[4],
		{Name: "extra", Decl: "text", Unique: true, Comment: "新增"}}
	if !reflect.DeepEqual(got.Columns, wantAfter) {
		t.Fatalf("columns after alter %+v", got.Columns)
	}

	// 删除主键列和带唯一约束的列，并把另一列改成被删列的名字。
	ddraft := db.TableDef{Columns: append([]db.ColumnDef(nil), got.Columns...)}
	ddraft.Columns[0].Drop = true
	ddraft.Columns[5].Drop = true
	ddraft.Columns[3].Name = "id"
	stmts, err = c.AlterTableSQL("persons", got, "persons", ddraft)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(strings.Join(stmts, "\n"))
	must(t, c.ApplyDDL(context.Background(), stmts))
	dropped, err := c.TableDef("persons")
	if err != nil {
		t.Fatal(err)
	}
	wantDropped := []db.ColumnDef{wantAfter[1], wantAfter[2], {Name: "id", Decl: "character varying(10)"}, wantAfter[4]}
	if !reflect.DeepEqual(dropped.Columns, wantDropped) {
		t.Fatalf("columns after drop %+v", dropped.Columns)
	}

	// 互换列名，并改主键。
	sdef, _ := c.TableDef("s")
	sdraft := db.TableDef{Columns: append([]db.ColumnDef(nil), sdef.Columns...)}
	sdraft.Columns[1].Name, sdraft.Columns[2].Name = "b", "a"
	if _, err := c.AlterTableSQL("s", sdef, "s", db.TableDef{Columns: []db.ColumnDef{{Name: "x"}}}); err == nil {
		t.Fatal("dropping columns should fail")
	}
	bad := db.TableDef{Columns: append([]db.ColumnDef(nil), sdef.Columns...)}
	bad.Columns[3].Decl = "text"
	if _, err := c.AlterTableSQL("s", sdef, "s", bad); err == nil {
		t.Fatal("changing a generated column should fail")
	}
	exec(t, c, "INSERT INTO s (a, b) VALUES (1, 2)")
	stmts, err = c.AlterTableSQL("s", sdef, "s", sdraft)
	if err != nil {
		t.Fatal(err)
	}
	must(t, c.ApplyDDL(context.Background(), stmts))
	if rows := query(t, c, "SELECT a, b FROM s"); rows[0][0] != int64(2) || rows[0][1] != int64(1) {
		t.Fatalf("swap %v", rows)
	}

	// 失败时整组回滚；用户事务中同样可以应用，并随外层事务回滚。
	before, _ := c.TableDef("s")
	failing := db.TableDef{Columns: append([]db.ColumnDef(nil), before.Columns...)}
	failing.Columns[1].Name = "renamed"
	failing.Columns = append(failing.Columns, db.ColumnDef{Name: "text_col", Decl: "text", NotNull: true, DefaultKind: db.NullDefault})
	stmts, err = c.AlterTableSQL("s", before, "s", failing)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, c, "INSERT INTO s (a, b) VALUES (3, 4)")
	if err := c.ApplyDDL(context.Background(), stmts); err == nil {
		t.Fatal("expected NOT NULL failure")
	}
	if after, _ := c.TableDef("s"); !reflect.DeepEqual(after, before) {
		t.Fatalf("partial change %+v", after)
	}
	exec(t, c, "BEGIN")
	ok := db.TableDef{Columns: append([]db.ColumnDef(nil), before.Columns...)}
	ok.Columns[1].Name = "renamed"
	stmts, _ = c.AlterTableSQL("s", before, "s", ok)
	must(t, c.ApplyDDL(context.Background(), stmts))
	exec(t, c, "ROLLBACK")
	if after, _ := c.TableDef("s"); !reflect.DeepEqual(after, before) {
		t.Fatalf("outer rollback %+v", after)
	}
}

// 带大写的 schema：不带限定的 SQL、元数据和行编辑必须落在同一个 schema。
func TestMixedCaseSchema(t *testing.T) {
	c := testConnSchema(t, "Sales")
	exec(t, c, `CREATE SCHEMA "Sales"`, `CREATE TABLE "Sales".items (id int PRIMARY KEY, name text)`, `INSERT INTO "Sales".items VALUES (1, 'a')`)
	if rows := query(t, c, "SELECT current_schema()"); rows[0][0] != "Sales" {
		t.Fatalf("current_schema %v", rows)
	}
	if rows := query(t, c, "SELECT name FROM items"); rows[0][0] != "a" {
		t.Fatalf("unqualified query %v", rows)
	}
	if rels, err := c.Relations(); err != nil || len(rels) != 1 || rels[0].Name != "items" {
		t.Fatalf("relations %v %v", rels, err)
	}
	cur, d := editable(t, c, "SELECT * FROM items")
	if cur == nil {
		t.Fatal("unqualified table should be editable")
	}
	loadDraft(t, cur, d)
	must(t, d.Set(0, 1, "b"))
	must(t, c.ApplyRows(context.Background(), d, d.Batch()))
	if rows := query(t, c, `SELECT name FROM "Sales".items`); rows[0][0] != "b" {
		t.Fatalf("after apply %v", rows)
	}
}

// 没有语句的输入不能返回 nil 游标。
func TestQueryWithoutStatement(t *testing.T) {
	c := testConn(t)
	for _, q := range []string{"", "-- c", ";"} {
		cur, err := c.Query(context.Background(), q)
		if err == nil {
			if cur == nil {
				t.Fatalf("%q: nil cursor without error", q)
			}
			cur.Close()
		}
	}
	query(t, c, "SELECT 1")
}

func TestListDatabases(t *testing.T) {
	testConn(t)
	cred, addr, _ := strings.Cut(os.Getenv("NSQL_TEST_POSTGRES"), "@")
	user, password, _ := strings.Cut(cred, ":")
	host, portText, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portText)
	names, err := ListDatabases(Options{Host: host, Port: port, User: user, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, "postgres") || slices.Contains(names, "template0") {
		t.Errorf("数据库列表 %v", names)
	}
}

func TestCancelPreservesSession(t *testing.T) {
	c := testConn(t)
	before := query(t, c, "SELECT pg_backend_pid()")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.AfterFunc(150*time.Millisecond, cancel)
	defer timer.Stop()
	start := time.Now()
	cur, err := c.Query(ctx, "SELECT pg_sleep(8), 42")
	if err == nil {
		err = cur.Fetch(ctx, func([]any) bool { return true })
		cur.Close()
	}
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel took %s: %v", time.Since(start), err)
	}
	if after := query(t, c, "SELECT pg_backend_pid()"); !reflect.DeepEqual(before, after) {
		t.Fatalf("session changed: %v -> %v", before, after)
	}
}
