package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func ddlTestConn(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "ddl.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestCreateTableDefinitions(t *testing.T) {
	conn := ddlTestConn(t)
	cols := []columnDef{
		{name: "id", decl: "INTEGER", primary: true},
		{name: "name", decl: "TEXT", notNull: true, unique: true},
		{name: "created", decl: "TEXT", defaultKind: timestampDefault},
		{name: "单价", decl: "DECIMAL(10,2)", defaultKind: numberDefault, value: "-1.25e1"},
		{name: `select "例`, decl: "VARCHAR(255)", defaultKind: textDefault, value: "O'Brien"},
		{name: "empty text", decl: "TEXT", defaultKind: textDefault},
		{name: "optional", decl: "BLOB", defaultKind: nullDefault},
	}
	const name = `users "表`
	query, err := createTableSQL(name, cols)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = conn.ExecContext(ctx, query); err != nil {
		t.Fatal(query, err)
	}
	got, err := columns(conn, name)
	if err != nil {
		t.Fatal(err)
	}
	var want []column
	for _, c := range cols {
		want = append(want, column{c.name, c.decl})
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %+v", got)
	}
	table := "main." + quoteName(name)
	if _, err = conn.ExecContext(ctx, "INSERT INTO "+table+" (name) VALUES ('Ada')"); err != nil {
		t.Fatal(err)
	}
	r, err := startQuery(conn, `SELECT id, name, created = strftime('%Y-%m-%d %H:%M:%S',created), 单价, "select ""例", "empty text", optional FROM `+table)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.readPage(0, 1); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.data, [][]string{{"1", "Ada", "1", "-12.5", "O'Brien", "", "NULL"}}) {
		t.Fatal(r.data)
	}
	for _, insert := range []string{"(name) VALUES (NULL)", "(name) VALUES ('Ada')", "(id,name) VALUES (1,'Other')"} {
		if _, err := conn.ExecContext(ctx, "INSERT INTO "+table+" "+insert); err == nil {
			t.Error("expected constraint error:", insert)
		}
	}
}

func TestInvalidDDL(t *testing.T) {
	c := columnDef{name: "id", decl: "INTEGER", primary: true}
	for _, tc := range []struct {
		table string
		cols  []columnDef
	}{
		{"  ", []columnDef{c}}, {"t", nil}, {"t", []columnDef{{decl: "TEXT"}}},
		{"t", []columnDef{c, {name: "ID", decl: "TEXT"}}}, {"t", []columnDef{c, {name: "b", decl: "INTEGER", primary: true}}},
		{"t", []columnDef{{name: "c", decl: "varchar(3); SELECT 1"}}},
		{"t", []columnDef{{name: "c", decl: "NUMERIC", defaultKind: numberDefault, value: "1+5"}}},
	} {
		if _, err := createTableSQL(tc.table, tc.cols); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
	for _, c := range []columnDef{{primary: true}, {unique: true}, {defaultKind: timestampDefault}, {notNull: true}, {notNull: true, defaultKind: nullDefault}} {
		c.name, c.decl = "extra", "TEXT"
		if _, err := c.sql(true); err == nil {
			t.Errorf("ADD accepted %+v", c)
		}
	}
}

func TestRenameWithActiveCursorInTransaction(t *testing.T) {
	w := newWorkbench(ddlTestConn(t), "", config{PageSize: 1})
	defer func() { w.result.close() }()
	w.submit(`CREATE TABLE "select" ("原 ""列" INTEGER)`)
	w.submit(`INSERT INTO "select" VALUES (1),(2),(3)`)
	w.submit(`CREATE TEMP TABLE "select" (other TEXT)`)
	w.submit("BEGIN")
	w.submit(previewQuery("select"))
	w.input.SetText("unfinished SQL", true)
	cursor := w.result
	w.selectObject("select", `原 "列`)
	key := func(k tcell.Key, r rune) {
		if ev := w.key(tcell.NewEventKey(k, r, tcell.ModNone)); ev != nil {
			w.dialog.frame.InputHandler()(ev, func(p tview.Primitive) { w.app.SetFocus(p) })
		}
	}
	for _, apply := range []bool{false, true} {
		key(tcell.KeyRune, 'e')
		key(tcell.KeyEnter, 0)
		f, ok := w.app.GetFocus().(*tview.InputField)
		if !ok || f.GetText() != `原 "列` {
			t.Fatal("expected rename form with raw column name")
		}
		f.SetText("new col")
		key(tcell.KeyTab, 0)
		key(tcell.KeyEnter, 0)
		key(tcell.KeyBacktab, 0)
		key(tcell.KeyEnter, 0)
		if w.result != cursor || cursor.rows == nil {
			t.Fatal("preview closed result cursor")
		}
		if !apply {
			key(tcell.KeyEscape, 0)
			key(tcell.KeyEscape, 0)
			if w.result != cursor || cursor.rows == nil {
				t.Fatal("cancel closed result cursor")
			}
			continue
		}
		key(tcell.KeyTab, 0)
		key(tcell.KeyEnter, 0)
	}
	if w.dialog != nil || cursor.rows != nil || w.input.GetText() != "unfinished SQL" {
		t.Fatal("apply did not close preview and cursor or changed SQL draft")
	}
	got := w.tree.GetCurrentNode().GetReference()
	if got != (columnNode{relation{"select", "table"}, column{"new col", "INTEGER"}}) {
		t.Fatal(got)
	}
	w.submit(previewQuery("select"))
	if w.result.columns[0] != "new col" || w.result.data[0][0] != "1" {
		t.Fatal(w.result)
	}
	w.submit("ROLLBACK")
	node := w.tree.GetCurrentNode()
	w.expand(node)
	if got := node.GetChildren()[0].GetReference().(columnNode).column.name; got != `原 "列` {
		t.Fatal(got)
	}
}

func TestReadOnlyTreeObjects(t *testing.T) {
	w := newWorkbench(ddlTestConn(t), "", config{PageSize: 10})
	defer func() { w.result.close() }()
	w.submit("CREATE VIRTUAL TABLE docs USING fts5(note)")
	w.submit("INSERT INTO docs VALUES ('example')")
	w.submit("CREATE VIEW notes AS SELECT note FROM docs")
	for _, group := range w.tree.GetRoot().GetChildren() {
		nodes := group.GetChildren()
		if len(nodes) != 1 {
			t.Fatal("expected one relation in", group.GetText(), nodes)
		}
		node := nodes[0]
		w.expand(node)
		col := node.GetChildren()[0]
		for _, target := range []*tview.TreeNode{node, col} {
			w.tree.SetCurrentNode(target)
			w.key(tcell.NewEventKey(tcell.KeyRune, 'e', tcell.ModNone))
			if w.dialog != nil {
				t.Fatal("unexpected edit form for", target.GetText())
			}
		}
		w.tree.SetCurrentNode(node)
		w.key(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone))
		if !reflect.DeepEqual(w.result.data, [][]string{{"example"}}) {
			t.Fatal(w.result.data)
		}
		w.focus(0)
	}
}

func TestAlterTableDraft(t *testing.T) {
	conn := ddlTestConn(t)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatal(query, err)
		}
	}
	exec(`CREATE TABLE items (a TEXT NOT NULL, b INTEGER, __NSQL_column TEXT, g INT AS (b*2));
		CREATE UNIQUE INDEX idx_a ON items(a);
		CREATE VIEW item_values AS SELECT a AS label, b AS price FROM items;
		INSERT INTO items(a,b) VALUES ('tea',7);`)
	original, err := columns(conn, "items")
	if err != nil {
		t.Fatal(err)
	}
	draft := []columnDef{{name: "b"}, {name: "A"}, {name: "__NSQL_column"}, {name: "g"},
		{name: "note", decl: "TEXT", notNull: true, defaultKind: textDefault, value: "it's new"}}
	queries, err := alterTableSQL(conn, "items", "products", original, draft)
	want := []string{
		`ALTER TABLE main."items" RENAME COLUMN "a" TO "__nsql_column_";`,
		`ALTER TABLE main."items" RENAME COLUMN "b" TO "A";`,
		`ALTER TABLE main."items" RENAME COLUMN "__nsql_column_" TO "b";`,
		`ALTER TABLE main."items" ADD COLUMN "note" TEXT NOT NULL DEFAULT 'it''s new';`,
		`ALTER TABLE main."items" RENAME TO "products";`,
	}
	if err != nil || !slices.Equal(queries, want) {
		t.Fatalf("preview = %q, err = %v", queries, err)
	}
	exec("BEGIN")
	exec("INSERT INTO main.items(a,b) VALUES ('coffee',5)")
	if err := applyDDL(conn, queries); err != nil {
		t.Fatal(err)
	}
	got, err := columns(conn, "products")
	if err != nil || !slices.Equal(got, []column{{"b", "TEXT"}, {"A", "INTEGER"}, {"__NSQL_column", "TEXT"}, {"g", "INT"}, {"note", "TEXT"}}) {
		t.Fatal(got, err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM main.products INDEXED BY idx_a WHERE b='tea' AND A=7 AND g=14 AND note='it''s new'`,
		`SELECT count(*) FROM item_values WHERE label='coffee' AND price=5`,
	} {
		var n int
		if err := conn.QueryRowContext(ctx, query).Scan(&n); err != nil || n != 1 {
			t.Fatal(query, n, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO products(b) VALUES ('tea')`); err == nil {
		t.Fatal("unique index no longer enforces the original column")
	}
	exec("ROLLBACK")
	restored, err := columns(conn, "items")
	if err != nil || !slices.Equal(restored, original) {
		t.Fatal(restored, err)
	}
	var count int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM item_values").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}

	// A collision at the last step must undo the swap and addition, while
	// preserving earlier work in the caller's transaction.
	exec("CREATE TABLE products (id INTEGER)")
	exec("BEGIN")
	exec("INSERT INTO main.items(a,b) VALUES ('coffee',5)")
	if err := applyDDL(conn, queries); err == nil {
		t.Fatal("expected table name collision")
	}
	restored, err = columns(conn, "items")
	if err != nil || !slices.Equal(restored, original) {
		t.Fatal(restored, err)
	}
	exec("COMMIT")
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM item_values").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}

	// SQLite can reject a rename while resolving an index on a shadowed table.
	exec("DROP TABLE products")
	exec("CREATE TEMP TABLE items (shadow TEXT)")
	if err := applyDDL(conn, queries); err != nil {
		restored, err = columns(conn, "items")
		if err != nil || !slices.Equal(restored, original) {
			t.Fatal(restored, err)
		}
	} else {
		edited, err := columns(conn, "products")
		if err != nil || !slices.Equal(edited, got) {
			t.Fatal(edited, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO temp.items(shadow) VALUES ('untouched')"); err != nil {
		t.Fatal(err)
	}
}

func TestAlterTableNames(t *testing.T) {
	conn := ddlTestConn(t)
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, "CREATE TABLE t (a,b); CREATE TABLE __NSQL_Table (x)"); err != nil {
		t.Fatal(err)
	}
	original := []column{{"a", ""}, {"b", ""}}
	for _, draft := range [][]columnDef{
		{{name: "c"}, {name: "C"}},
		{{name: "a"}, {name: "b"}, {name: "A", decl: "TEXT"}},
		{{name: "a"}, {name: "b"}, {name: "c", decl: "TEXT", unique: true}},
	} {
		if _, err := alterTableSQL(conn, "t", "t", original, draft); err == nil {
			t.Fatal("accepted", draft)
		}
	}
	for _, tc := range []struct {
		table string
		draft []columnDef
		want  []string
	}{
		{"t", []columnDef{{name: "a"}, {name: "b"}}, nil},
		{"T", []columnDef{{name: "b"}, {name: "B2"}, {name: "a", decl: "TEXT"}}, []string{
			`ALTER TABLE main."t" RENAME COLUMN "b" TO "B2";`,
			`ALTER TABLE main."t" RENAME COLUMN "a" TO "b";`,
			`ALTER TABLE main."t" ADD COLUMN "a" TEXT;`,
			`ALTER TABLE main."t" RENAME TO "__nsql_table_";`,
			`ALTER TABLE main."__nsql_table_" RENAME TO "T";`,
		}},
	} {
		q, err := alterTableSQL(conn, "t", tc.table, original, tc.draft)
		if err != nil || !slices.Equal(q, tc.want) {
			t.Fatal(q, err)
		}
		if len(q) > 0 {
			if err := applyDDL(conn, q); err != nil {
				t.Fatal(strings.Join(q, "\n"), err)
			}
		}
	}
}
