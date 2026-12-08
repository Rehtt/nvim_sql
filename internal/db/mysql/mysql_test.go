package mysql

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
	"sync/atomic"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// 集成测试需要一个 MySQL 服务，例如：
//
//	podman run -d --name nsql-mysql -e MYSQL_ROOT_PASSWORD=nsqltest -p 127.0.0.1:13306:3306 docker.io/library/mysql:8.4
//	NSQL_TEST_MYSQL='root:nsqltest@127.0.0.1:13306' go test ./internal/db/mysql
func testOptions(t *testing.T) Options {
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
	return Options{Host: host, Port: port, User: user, Password: password, Database: "mysql"}
}

// testConn 为测试新建数据库，并在结束时删除。
func testConn(t *testing.T) *Conn {
	t.Helper()
	opts := testOptions(t)
	admin, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Database = fmt.Sprintf("nsql_test_%d", time.Now().UnixNano())
	exec(t, admin, "CREATE DATABASE "+quoteName(opts.Database))
	t.Cleanup(func() {
		admin.ExecContext(context.Background(), "DROP DATABASE "+quoteName(opts.Database))
		admin.Close()
	})
	conn, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func exec(t *testing.T, c *Conn, queries ...string) {
	t.Helper()
	for _, q := range queries {
		if _, err := c.ExecContext(context.Background(), q); err != nil {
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
		"CREATE TABLE users (id INT PRIMARY KEY, name VARCHAR(20) COMMENT '姓名', score DOUBLE, raw VARBINARY(4), born DATE, big BIGINT UNSIGNED, f FLOAT)",
		"CREATE VIEW v AS SELECT id FROM users",
		"INSERT INTO users VALUES (1, 'a', 1.5, X'00ff', '2020-01-02', 18446744073709551615, 0.1)")
	rels, err := c.Relations()
	if err != nil {
		t.Fatal(err)
	}
	if want := []db.Relation{{Name: "users", Kind: "table"}, {Name: "v", Kind: "view"}}; !reflect.DeepEqual(rels, want) {
		t.Fatalf("relations %v", rels)
	}
	cols, err := c.Columns("users")
	if err != nil || len(cols) != 7 || cols[1] != (db.Column{Name: "name", Decl: "VARCHAR(20)", Comment: "姓名"}) {
		t.Fatalf("columns %v %v", cols, err)
	}
	got := query(t, c, "SELECT * FROM users")
	want := []any{int64(1), "a", 1.5, []byte{0, 0xff}, "2020-01-02", "18446744073709551615", 0.1}
	if !reflect.DeepEqual(got, [][]any{want}) {
		t.Fatalf("row %#v", got)
	}
	cur, err := c.Query(context.Background(), "UPDATE users SET name = 'b'")
	if err != nil || len(cur.Columns()) != 0 {
		t.Fatalf("update %v", err)
	}
	cur.Close()
	if _, err := c.Query(context.Background(), "SELECT nope FROM users"); err == nil {
		t.Fatal("expected error")
	}
	v1, _ := c.SchemaVersion()
	exec(t, c, "ALTER TABLE users ADD COLUMN extra INT")
	if v2, _ := c.SchemaVersion(); v1 == v2 {
		t.Fatal("schema version did not change")
	}
}

// 分页游标打开时，结构树和补全仍能读取元数据。
func TestMetadataWhileCursorOpen(t *testing.T) {
	c := testConn(t)
	exec(t, c, "CREATE TABLE t (id INT)", "INSERT INTO t VALUES (1), (2), (3)")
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

func TestReadDDL(t *testing.T) {
	c := testConn(t)
	ctx := context.Background()
	const table = "order`items"
	const view = "item names"
	exec(t, c, "CREATE TABLE "+quoteName(table)+" (id INT PRIMARY KEY, label VARCHAR(32))",
		"CREATE VIEW "+quoteName(view)+" AS SELECT label FROM "+quoteName(table))
	cur, err := c.Query(ctx, "SELECT 1 UNION ALL SELECT 2")
	must(t, err)
	defer cur.Close()
	for _, test := range []struct {
		name string
		want []string
	}{
		{table, []string{"CREATE TABLE " + quoteName(table), "PRIMARY KEY (`id`)"}},
		{view, []string{" VIEW " + quoteName(view) + " AS ", "`label`"}},
	} {
		ddl, err := c.DDL(ctx, db.Relation{Name: test.name})
		must(t, err)
		for _, want := range test.want {
			if !strings.Contains(ddl, want) {
				t.Errorf("%s 的 DDL 缺少 %q：%s", test.name, want, ddl)
			}
		}
		if !strings.HasSuffix(ddl, ";") || strings.HasSuffix(ddl, ";;") {
			t.Errorf("%s 的 DDL 未以一个分号结尾：%s", test.name, ddl)
		}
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

func TestUniqueIndexes(t *testing.T) {
	c := testConn(t)
	exec(t, c, `CREATE TABLE items (seq INT, tenant INT, label VARCHAR(20),
 PRIMARY KEY (tenant, seq), UNIQUE KEY a_prefix (tenant, label(3)),
 UNIQUE KEY b_label (label), UNIQUE KEY c_prefix (label(3), seq))`)
	check := func(t *testing.T) {
		t.Helper()
		got, err := c.uniqueIndexes(context.Background(), "items")
		must(t, err)
		want := []uniqueIndex{{"PRIMARY", []string{"tenant", "seq"}}, {"b_label", []string{"label"}}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("indexes = %v, want %v", got, want)
		}
	}
	check(t)
	t.Run("functional", func(t *testing.T) {
		if len(query(t, c, "SHOW COLUMNS FROM information_schema.STATISTICS LIKE 'EXPRESSION'")) == 0 {
			t.Skip("此版本不支持函数索引")
		}
		exec(t, c, "CREATE UNIQUE INDEX d_expr ON items (tenant, (LOWER(label)), seq)")
		check(t)
	})
}

func TestRowEditing(t *testing.T) {
	c := testConn(t)
	exec(t, c,
		"CREATE TABLE items (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(20) NOT NULL, note TEXT, g INT AS (CHAR_LENGTH(name)), secret INT INVISIBLE DEFAULT 7)",
		"INSERT INTO items (name, note) VALUES ('a', 'x\\\\y'), ('b', NULL), ('c', 'z')")

	for _, q := range []string{
		"SELECT count(*) FROM items", "SELECT DISTINCT name FROM items", "SELECT * FROM items JOIN items AS b",
		"SELECT * FROM (SELECT * FROM items) AS s", "SELECT * FROM v",
		`SELECT id, "name" FROM items WHERE 1 = (SELECT 1)`, "SELECT * FROM items WHERE id = ?",
	} {
		if cur, d := editable(t, c, q); cur != nil || d != nil {
			cur.Close()
			t.Errorf("%s should be read-only", q)
		}
	}

	// 反斜杠转义和 # 注释按 MySQL 词法识别，查询仍可编辑，缺少的基表列会补读。
	cur, d := editable(t, c, "SELECT name FROM items WHERE note = 'a\\'b' OR note = 'x\\\\y' # tail\n")
	if cur == nil {
		t.Fatal("expected editable with backslash escapes")
	}
	if rows := loadDraft(t, cur, d); len(rows) != 1 || rows[0][0] != "a" {
		t.Fatalf("backslash query rows %v", rows)
	}
	// 双引号是字符串常量，不映射到基表列。
	cur, d = editable(t, c, `SELECT id, "name" FROM items`)
	if cur == nil || !reflect.DeepEqual(d.Fields, []int{0, -1}) {
		t.Fatalf("double-quoted fields %v", d)
	}
	cur.Close()

	cur, d = editable(t, c, "SELECT name AS id, i.note FROM items AS i ORDER BY id")
	if cur == nil {
		t.Fatal("expected editable")
	}
	if !reflect.DeepEqual(cur.Columns(), []string{"id", "note"}) || !reflect.DeepEqual(d.Fields, []int{1, 2}) {
		t.Fatalf("columns %v fields %v", cur.Columns(), d.Fields)
	}
	rows := loadDraft(t, cur, d)
	if len(rows) != 3 || d.Original[0][0] != int64(1) || d.Original[0][4] != int64(7) || d.Original[0][2] != `x\y` {
		t.Fatalf("snapshot %v", d.Original)
	}
	// 改删要求结果中投影了完整主键。
	if err := d.Set(0, 2, "new"); err == nil {
		t.Fatal("expected missing key error")
	}

	cur, d = editable(t, c, "SELECT * FROM items ORDER BY id")
	loadDraft(t, cur, d)
	if len(d.Fields) != 4 {
		t.Fatalf("invisible column should not be in *: %v", d.Fields)
	}
	must(t, d.Set(0, 2, `it's \ ok`))
	must(t, d.Set(1, 1, "b"))
	must(t, d.ToggleDelete(2))
	d.Add(0, map[int]any{1: "d"})
	batch := d.Batch()
	if s := c.RowSQL(d, batch[1]); !strings.Contains(s, `'it''s \\ ok'`) {
		t.Fatalf("literal %s", s)
	}
	must(t, c.ApplyRows(context.Background(), d, batch))
	got := query(t, c, "SELECT id, name, note FROM items ORDER BY id")
	want := [][]any{{int64(1), "a", `it's \ ok`}, {int64(2), "b", nil}, {int64(4), "d", nil}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after apply %v", got)
	}

	// 原值被他人修改时整批回滚。
	cur, d = editable(t, c, "SELECT * FROM items ORDER BY id")
	loadDraft(t, cur, d)
	must(t, d.Set(0, 1, "x"))
	must(t, d.Set(1, 1, "y"))
	exec(t, c, "UPDATE items SET note = 'changed' WHERE id = 2")
	if err := c.ApplyRows(context.Background(), d, d.Batch()); err == nil || !strings.Contains(err.Error(), "note") {
		t.Fatalf("expected conflict, got %v", err)
	}
	if got := query(t, c, "SELECT name FROM items WHERE id = 1"); got[0][0] != "a" {
		t.Fatalf("partial apply %v", got)
	}

	// 外层事务中用保存点，事务仍由用户结束。
	exec(t, c, "START TRANSACTION")
	cur, d = editable(t, c, "SELECT * FROM items ORDER BY id")
	loadDraft(t, cur, d)
	must(t, d.Set(0, 1, "tx"))
	must(t, c.ApplyRows(context.Background(), d, d.Batch()))
	exec(t, c, "ROLLBACK")
	if got := query(t, c, "SELECT name FROM items WHERE id = 1"); got[0][0] != "a" {
		t.Fatalf("rollback %v", got)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSchemaEditing(t *testing.T) {
	c := testConn(t)
	create, err := c.CreateTableSQL("t1", db.TableDef{Comment: "表", Columns: []db.ColumnDef{
		{Name: "id", Decl: "INT", Primary: true},
		{Name: "name", Decl: "VARCHAR(10)", NotNull: true, Unique: true, DefaultKind: db.TextDefault, Value: `a'\b`, Comment: "名"},
		{Name: "at", Decl: "TIMESTAMP", DefaultKind: db.TimestampDefault},
	}})
	must(t, err)
	must(t, c.ApplyDDL(context.Background(), []string{create}))
	def, err := c.TableDef("t1")
	must(t, err)
	want := db.TableDef{Comment: "表", Columns: []db.ColumnDef{
		{Name: "id", Decl: "INT", Primary: true, NotNull: true},
		{Name: "name", Decl: "VARCHAR(10)", NotNull: true, Unique: true, DefaultKind: db.TextDefault, Value: `a'\b`, Comment: "名"},
		{Name: "at", Decl: "TIMESTAMP", DefaultKind: db.TimestampDefault},
	}}
	if !reflect.DeepEqual(def, want) {
		t.Fatalf("table def\n got %+v\nwant %+v", def, want)
	}

	exec(t, c, "INSERT INTO t1 (id, name) VALUES (1, 'x')", "ALTER TABLE t1 ADD COLUMN g INT AS (id + 1) COMMENT 'gen'")
	def, err = c.TableDef("t1")
	must(t, err)
	if !def.Columns[3].ReadOnly {
		t.Fatal("generated column should be read-only")
	}
	draft := def
	draft.Comment = ""
	draft.Columns = append([]db.ColumnDef{}, def.Columns...)
	// 互换列名，改类型和约束，给生成列改名改注释，追加一列。
	draft.Columns[0].Primary = false
	draft.Columns[1].Name, draft.Columns[2].Name = "at", "name"
	draft.Columns[1].Unique, draft.Columns[1].Primary = false, true
	draft.Columns[2].Decl = "DATETIME"
	draft.Columns[3].Name, draft.Columns[3].Comment = "g2", "新注释"
	draft.Columns = append(draft.Columns, db.ColumnDef{Name: "n", Decl: "INT", NotNull: true, DefaultKind: db.NumberDefault, Value: "5"})
	queries, err := c.AlterTableSQL("t1", def, "t1-new", draft)
	must(t, err)
	t.Log(strings.Join(queries, "\n"))
	must(t, c.ApplyDDL(context.Background(), queries))
	def, err = c.TableDef("t1-new")
	must(t, err)
	want = db.TableDef{Columns: []db.ColumnDef{
		{Name: "id", Decl: "INT", NotNull: true},
		{Name: "at", Decl: "VARCHAR(10)", Primary: true, NotNull: true, DefaultKind: db.TextDefault, Value: `a'\b`, Comment: "名"},
		{Name: "name", Decl: "DATETIME", DefaultKind: db.TimestampDefault},
		{Name: "g2", Decl: "INT", Comment: "新注释", ReadOnly: true},
		{Name: "n", Decl: "INT", NotNull: true, DefaultKind: db.NumberDefault, Value: "5"},
	}}
	if !reflect.DeepEqual(def, want) {
		t.Fatalf("after alter\n got %+v\nwant %+v", def, want)
	}
	if got := query(t, c, "SELECT g2, n FROM `t1-new`"); !reflect.DeepEqual(got, [][]any{{int64(2), int64(5)}}) {
		t.Fatalf("data %v", got)
	}

	// 删除主键列和普通列，并把另一列改成被删列的名字。
	draft = def
	draft.Columns = append([]db.ColumnDef{}, def.Columns...)
	draft.Columns[1].Drop = true
	draft.Columns[2].Drop = true
	draft.Columns[4].Name = "at"
	queries, err = c.AlterTableSQL("t1-new", def, "t1-new", draft)
	must(t, err)
	t.Log(strings.Join(queries, "\n"))
	must(t, c.ApplyDDL(context.Background(), queries))
	def, err = c.TableDef("t1-new")
	must(t, err)
	want = db.TableDef{Columns: []db.ColumnDef{
		{Name: "id", Decl: "INT", NotNull: true},
		{Name: "g2", Decl: "INT", Comment: "新注释", ReadOnly: true},
		{Name: "at", Decl: "INT", NotNull: true, DefaultKind: db.NumberDefault, Value: "5"},
	}}
	if !reflect.DeepEqual(def, want) {
		t.Fatalf("after drop\n got %+v\nwant %+v", def, want)
	}

	// 失败的 ALTER 不留下部分修改；事务中拒绝执行 DDL。
	bad := []string{"ALTER TABLE `t1-new` RENAME COLUMN id TO id2, ADD COLUMN x INT NOT NULL DEFAULT 'oops'"}
	if err := c.ApplyDDL(context.Background(), bad); err == nil {
		t.Fatal("expected error")
	}
	if cols, _ := c.Columns("t1-new"); cols[0].Name != "id" {
		t.Fatalf("partial alter %v", cols)
	}
	exec(t, c, "BEGIN")
	if err := c.ApplyDDL(context.Background(), []string{"DROP TABLE `t1-new`"}); err == nil || !strings.Contains(err.Error(), "事务") {
		t.Fatalf("expected transaction error, got %v", err)
	}
	exec(t, c, "ROLLBACK")
}

// ANSI_QUOTES 和 NO_BACKSLASH_ESCAPES 下 vitess 的词法与服务器不同，相关查询按只读处理。
func TestEditableSqlMode(t *testing.T) {
	c := testConn(t)
	exec(t, c, "CREATE TABLE items (id INT PRIMARY KEY, name VARCHAR(20))", "INSERT INTO items VALUES (1, 'a')")
	for _, tc := range []struct {
		ansi, noBackslash bool
		query             string
		editable          bool
	}{
		{false, false, `SELECT id, name FROM items WHERE name = 'a\'b' OR id = 1`, true},
		{true, false, `SELECT id, "name" FROM items`, false},
		{true, false, `SELECT id, name FROM items`, true},
		{false, true, `SELECT id, name FROM items WHERE name = 'a\\'`, false},
		{false, true, `SELECT id, name FROM items`, true},
	} {
		c.ansiQuotes, c.noBackslash = tc.ansi, tc.noBackslash
		cur, _ := editable(t, c, tc.query)
		if (cur != nil) != tc.editable {
			t.Errorf("ansi=%v noBackslash=%v %s: editable=%v", tc.ansi, tc.noBackslash, tc.query, cur != nil)
		}
		if cur != nil {
			cur.Close()
		}
	}
}

func TestListDatabases(t *testing.T) {
	conn := testConn(t)
	names, err := ListDatabases(testOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, conn.database) || !slices.Contains(names, "mysql") {
		t.Errorf("数据库列表 %v 缺少 %s 或 mysql", names, conn.database)
	}
}

func TestCustomDialAndOnClose(t *testing.T) {
	opts := testOptions(t)
	var dialCalls atomic.Int32
	var dialer net.Dialer
	opts.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCalls.Add(1)
		return dialer.DialContext(ctx, network, addr)
	}
	if _, err := ListDatabases(opts); err != nil {
		t.Fatal(err)
	}
	if dialCalls.Swap(0) == 0 {
		t.Error("ListDatabases 未调用自定义拨号函数")
	}

	closeErr := errors.New("关闭回调错误")
	closeCalls := 0
	opts.OnClose = func() error {
		closeCalls++
		return closeErr
	}
	conn, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	if dialCalls.Load() == 0 || closeCalls != 0 {
		t.Errorf("Open 成功后拨号 %d 次，关闭回调 %d 次", dialCalls.Load(), closeCalls)
	}
	if err := conn.Close(); !errors.Is(err, closeErr) {
		t.Errorf("Close 错误 = %v，期望包含 %v", err, closeErr)
	}
	conn.Close()
	if closeCalls != 1 {
		t.Errorf("Close 后回调 %d 次，期望 1 次", closeCalls)
	}

	closeCalls = 0
	opts.Password += "-wrong"
	conn, err = Open(opts)
	if conn != nil {
		conn.Close()
		t.Fatal("密码错误时 Open 成功")
	}
	var authErr *gomysql.MySQLError
	if !errors.As(err, &authErr) || authErr.Number != 1045 || !errors.Is(err, closeErr) {
		t.Errorf("Open 错误 = %v，期望包含认证和关闭回调错误", err)
	}
	if closeCalls != 1 {
		t.Errorf("Open 失败后回调 %d 次，期望 1 次", closeCalls)
	}
}

func TestCancelPreservesSession(t *testing.T) {
	c := testConn(t)
	before := query(t, c, "SELECT CONNECTION_ID()")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.AfterFunc(150*time.Millisecond, cancel)
	defer timer.Stop()
	start := time.Now()
	cur, err := c.Query(ctx, "SELECT SLEEP(8), 42")
	if err == nil {
		err = cur.Fetch(ctx, func([]any) bool { return true })
		cur.Close()
	}
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel took %s: %v", time.Since(start), err)
	}
	if after := query(t, c, "SELECT CONNECTION_ID()"); !reflect.DeepEqual(before, after) {
		t.Fatalf("session changed: %v -> %v", before, after)
	}
}
