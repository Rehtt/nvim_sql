package sqlite

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestTableComments(t *testing.T) {
	conn := ddlTestConn(t)
	query, err := conn.CreateTableSQL("users", db.TableDef{Comment: "用户", Columns: []db.ColumnDef{
		{Name: "id", Decl: "INTEGER", Primary: true, Comment: "主键"},
		{Name: "name", Decl: "TEXT"},
		{Name: "note", Decl: "TEXT", DefaultKind: db.TextDefault, Value: "a,b /* x", Comment: "备注"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := "CREATE TABLE main.\"users\" ( /* 用户 */\n  \"id\" INTEGER PRIMARY KEY /* 主键 */,\n  \"name\" TEXT,\n  \"note\" TEXT DEFAULT 'a,b /* x' /* 备注 */\n);"
	if query != want {
		t.Fatalf("%q", query)
	}
	if err := conn.ApplyDDL(context.Background(), []string{query}); err != nil {
		t.Fatal(err)
	}
	def, err := conn.TableDef("users")
	if err != nil {
		t.Fatal(err)
	}
	add := db.ColumnDef{Name: "age", Decl: "INTEGER", Comment: "年龄"}
	q, err := conn.AlterTableSQL("users", def, "users", db.TableDef{Comment: def.Comment, Columns: append(slices.Clone(def.Columns), add)})
	if err != nil || len(q) != 1 {
		t.Fatal(q, err)
	}
	if err := conn.ApplyDDL(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	cols, err := conn.Columns("users")
	if err != nil {
		t.Fatal(err)
	}
	var comments []string
	for _, c := range cols {
		comments = append(comments, c.Comment)
	}
	if !slices.Equal(comments, []string{"主键", "", "备注", "年龄"}) {
		t.Fatalf("%q", comments)
	}
	def, err = conn.TableDef("users")
	if err != nil || def.Comment != "用户" || def.Columns[2].Value != "a,b /* x" || def.Columns[2].ReadOnly {
		t.Fatalf("%+v %v", def, err)
	}
	for _, bad := range []string{"a */ b", "x\x00"} {
		if _, err := conn.CreateTableSQL("t", db.TableDef{Comment: bad, Columns: def.Columns}); err == nil {
			t.Error("accepted table comment", bad)
		}
		if _, err := columnSQL(db.ColumnDef{Name: "c", Decl: "TEXT", Comment: bad}, false); err == nil {
			t.Error("accepted column comment", bad)
		}
	}

	// Comments written by hand in either style are read back.
	if _, err := conn.ExecContext(context.Background(), "CREATE TABLE hand ( -- 手写\n  a INT, -- 列 a\n  b TEXT -- 列 b\n  , c /* 列 c */ TEXT\n)"); err != nil {
		t.Fatal(err)
	}
	def, err = conn.TableDef("hand")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{def.Comment}
	for _, c := range def.Columns {
		got = append(got, c.Comment)
	}
	if !slices.Equal(got, []string{"手写", "列 a", "列 b", "列 c"}) {
		t.Fatalf("%q", got)
	}
}

func TestAlterColumnAttributes(t *testing.T) {
	conn := ddlTestConn(t)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatal(query, err)
		}
	}
	exec(`CREATE TABLE items (
		id INTEGER PRIMARY KEY,
		a text,
		price REAL CHECK (price > 0),
		b INT,
		g INT AS (b*2),
		UNIQUE (a, b)
	);
	CREATE INDEX idx_b ON items(b);
	CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN UPDATE items SET b = b + 1 WHERE id = new.id; END;
	CREATE VIEW item_view AS SELECT a, b FROM items;
	INSERT INTO items(id, a, price, b) VALUES (5, 'tea', 1.5, 7);
	CREATE TABLE plain (x TEXT);
	INSERT INTO plain(rowid, x) VALUES (9, 'kept');`)
	def, err := conn.TableDef("items")
	if err != nil {
		t.Fatal(err)
	}
	var readOnly []bool
	for _, c := range def.Columns {
		readOnly = append(readOnly, c.ReadOnly)
	}
	if !slices.Equal(readOnly, []bool{false, false, true, false, true}) || def.Columns[1].Decl != "TEXT" {
		t.Fatalf("%+v", def.Columns)
	}
	draft := renamed(def, "id", "label")
	draft.Comment = "商品"
	draft.Columns[1].NotNull = true
	draft.Columns[1].DefaultKind, draft.Columns[1].Value = db.TextDefault, "none"
	draft.Columns[1].Comment = "名称"
	draft.Columns[2].Comment = "价格"
	draft.Columns[3].Decl = "NUMERIC"
	queries, err := conn.AlterTableSQL("items", def, "items", draft)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(queries, "\n")
	if !strings.Contains(queries[0], `"a" TEXT NOT NULL DEFAULT 'none' /* 名称 */,`) || !strings.Contains(queries[0], "price REAL CHECK (price > 0) /* 价格 */,") ||
		!strings.Contains(queries[0], "UNIQUE (a, b)") || queries[len(queries)-1] != `ALTER TABLE main."items" RENAME COLUMN "a" TO "label";` {
		t.Fatal(all)
	}
	exec("BEGIN")
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		t.Fatal(all, err)
	}
	got, err := conn.TableDef("items")
	if err != nil {
		t.Fatal(err)
	}
	if got.Comment != "商品" || got.Columns[1] != (db.ColumnDef{Name: "label", Decl: "TEXT", Comment: "名称", NotNull: true, DefaultKind: db.TextDefault, Value: "none"}) ||
		got.Columns[2].Comment != "价格" || got.Columns[3].Decl != "NUMERIC" {
		t.Fatalf("%+v", got)
	}
	for _, query := range []string{
		`SELECT count(*) FROM items INDEXED BY idx_b WHERE id = 5 AND label = 'tea' AND b = 8 AND g = 16`,
		`SELECT count(*) FROM item_view WHERE label = 'tea'`,
		`SELECT count(*) = 3 FROM sqlite_schema WHERE name IN ('idx_b', 'items_ai', 'item_view')`,
	} {
		var n int
		if err := conn.QueryRowContext(ctx, query).Scan(&n); err != nil || n != 1 {
			t.Fatal(query, n, err)
		}
	}
	exec("INSERT INTO items(id, price, b) VALUES (6, 2, 1)")
	var label string
	var b int
	if err := conn.QueryRowContext(ctx, "SELECT label, b FROM items WHERE id = 6").Scan(&label, &b); err != nil || label != "none" || b != 2 {
		t.Fatal(label, b, err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO items(price) VALUES (-1)"); err == nil {
		t.Fatal("CHECK constraint was lost")
	}
	exec("ROLLBACK")
	if restored, err := conn.TableDef("items"); err != nil || !reflect.DeepEqual(restored, def) {
		t.Fatal(restored, err)
	}

	// Read-only columns accept only renames and comments.
	bad := renamed(def)
	bad.Columns[2].NotNull = true
	if _, err := conn.AlterTableSQL("items", def, "items", bad); err == nil {
		t.Fatal("changed a read-only column")
	}

	// A rebuild keeps rowids of tables without an INTEGER PRIMARY KEY.
	plain, err := conn.TableDef("plain")
	if err != nil {
		t.Fatal(err)
	}
	draft = renamed(plain)
	draft.Columns[0].Comment = "说明"
	queries, err = conn.AlterTableSQL("plain", plain, "plain", draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		t.Fatal(err)
	}
	var id int
	if err := conn.QueryRowContext(ctx, "SELECT rowid FROM plain WHERE x = 'kept'").Scan(&id); err != nil || id != 9 {
		t.Fatal(id, err)
	}

	// Table options survive a rebuild.
	exec(`CREATE TABLE kv (k TEXT PRIMARY KEY, v INTEGER) WITHOUT ROWID, STRICT; INSERT INTO kv VALUES ('a', 1);`)
	kv, err := conn.TableDef("kv")
	if err != nil {
		t.Fatal(err)
	}
	draft = renamed(kv)
	draft.Columns[1].Comment = "值"
	if queries, err = conn.AlterTableSQL("kv", kv, "kv", draft); err != nil {
		t.Fatal(err)
	}
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		t.Fatal(strings.Join(queries, "\n"), err)
	}
	var options string
	if err := conn.QueryRowContext(ctx, "SELECT wr || strict FROM pragma_table_list WHERE name = 'kv'").Scan(&options); err != nil || options != "11" {
		t.Fatal(options, err)
	}

	// AUTOINCREMENT keeps its sequence across a rebuild.
	exec(`CREATE TABLE seq (id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT);
	INSERT INTO seq(id, v) VALUES (40, 'x'); DELETE FROM seq;`)
	seqDef, err := conn.TableDef("seq")
	if err != nil || !seqDef.Columns[0].ReadOnly {
		t.Fatal(seqDef, err)
	}
	draft = renamed(seqDef)
	draft.Columns[0].Comment = "自增"
	draft.Columns[1].NotNull = true
	if queries, err = conn.AlterTableSQL("seq", seqDef, "seq", draft); err != nil {
		t.Fatal(err)
	}
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		t.Fatal(strings.Join(queries, "\n"), err)
	}
	var next int
	if err := conn.QueryRowContext(ctx, "INSERT INTO seq(v) VALUES ('y') RETURNING id").Scan(&next); err != nil || next != 41 {
		t.Fatal(next, err)
	}

	// Rebuilding a referenced table must not run ON DELETE actions.
	exec(`CREATE TABLE parent (id INTEGER PRIMARY KEY, name TEXT);
	CREATE TABLE child (pid INTEGER REFERENCES parent(id) ON DELETE CASCADE);
	INSERT INTO parent VALUES (1, 'p');
	INSERT INTO child VALUES (1);
	PRAGMA foreign_keys = ON;`)
	parent, err := conn.TableDef("parent")
	if err != nil {
		t.Fatal(err)
	}
	draft = renamed(parent)
	draft.Columns[1].Comment = "名称"
	queries, err = conn.AlterTableSQL("parent", parent, "parent", draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		t.Fatal(err)
	}
	var children int
	var fk bool
	if err := conn.QueryRowContext(ctx, "SELECT count(*), (SELECT foreign_keys FROM pragma_foreign_keys) FROM child").Scan(&children, &fk); err != nil || children != 1 || !fk {
		t.Fatal(children, fk, err)
	}
	exec("BEGIN")
	draft.Columns[1].Comment = "其他"
	if _, err := conn.AlterTableSQL("parent", parent, "parent", draft); err == nil || !strings.Contains(err.Error(), "foreign_keys") {
		t.Fatal(err)
	}
	exec("ROLLBACK")
}
