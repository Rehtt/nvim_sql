package sqlite

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestReadDDL(t *testing.T) {
	conn := ddlTestConn(t)
	ctx := context.Background()
	const table = `CREATE TABLE items (/* 商品 */ name TEXT UNIQUE /* 名称 */, price INTEGER)`
	const trigger = `CREATE TRIGGER items_price AFTER INSERT ON items BEGIN UPDATE items SET price = 0 WHERE price IS NULL; END`
	const index = `CREATE INDEX items_price_idx ON items (price)`
	const view = `CREATE VIEW item_names AS SELECT name FROM items`
	const virtual = `CREATE VIRTUAL TABLE notes USING fts5(body)`
	for _, statement := range []string{table, trigger, index, view, virtual, `CREATE TEMP TABLE items (temporary TEXT)`} {
		execRowsSQL(t, conn, statement+";")
	}
	for _, test := range []struct{ name, want string }{
		{"items", table + ";\n\n" + trigger + ";\n\n" + index + ";"},
		{"item_names", view + ";"},
		{"notes", virtual + ";"},
	} {
		got, err := conn.DDL(ctx, db.Relation{Name: test.name})
		if err != nil || got != test.want {
			t.Errorf("%s 的 DDL = %q，期望 %q，错误 %v", test.name, got, test.want, err)
		}
	}
}

func TestCreateTableDefinitions(t *testing.T) {
	conn := ddlTestConn(t)
	cols := []db.ColumnDef{
		{Name: "id", Decl: "INTEGER", Primary: true},
		{Name: "name", Decl: "TEXT", NotNull: true, Unique: true},
		{Name: "created", Decl: "TEXT", DefaultKind: db.TimestampDefault},
		{Name: "单价", Decl: "DECIMAL(10,2)", DefaultKind: db.NumberDefault, Value: "-1.25e1"},
		{Name: `select "例`, Decl: "VARCHAR(255)", DefaultKind: db.TextDefault, Value: "O'Brien"},
		{Name: "empty text", Decl: "TEXT", DefaultKind: db.TextDefault},
		{Name: "optional", Decl: "BLOB", DefaultKind: db.NullDefault},
	}
	const name = `users "表`
	query, err := conn.CreateTableSQL(name, db.TableDef{Columns: cols})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = conn.ExecContext(ctx, query); err != nil {
		t.Fatal(query, err)
	}
	got, err := conn.Columns(name)
	if err != nil {
		t.Fatal(err)
	}
	var want []db.Column
	for _, c := range cols {
		want = append(want, db.Column{Name: c.Name, Decl: c.Decl})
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
	conn := ddlTestConn(t)
	c := db.ColumnDef{Name: "id", Decl: "INTEGER", Primary: true}
	for _, tc := range []struct {
		table string
		cols  []db.ColumnDef
	}{
		{"  ", []db.ColumnDef{c}}, {"t", nil}, {"t", []db.ColumnDef{{Decl: "TEXT"}}},
		{"t", []db.ColumnDef{c, {Name: "ID", Decl: "TEXT"}}}, {"t", []db.ColumnDef{c, {Name: "b", Decl: "INTEGER", Primary: true}}},
		{"t", []db.ColumnDef{{Name: "c", Decl: "varchar(3); SELECT 1"}}},
		{"t", []db.ColumnDef{{Name: "c", Decl: "NUMERIC", DefaultKind: db.NumberDefault, Value: "1+5"}}},
	} {
		if _, err := conn.CreateTableSQL(tc.table, db.TableDef{Columns: tc.cols}); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
	for _, c := range []db.ColumnDef{{Primary: true}, {Unique: true}, {DefaultKind: db.TimestampDefault}, {NotNull: true}, {NotNull: true, DefaultKind: db.NullDefault}} {
		c.Name, c.Decl = "extra", "TEXT"
		if _, err := columnSQL(c, true); err == nil {
			t.Errorf("ADD accepted %+v", c)
		}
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
	original, err := conn.Columns("items")
	if err != nil {
		t.Fatal(err)
	}
	def, err := conn.TableDef("items")
	if err != nil {
		t.Fatal(err)
	}
	draft := renamed(def, "b", "A", "__NSQL_column", "g")
	draft.Columns = append(draft.Columns, db.ColumnDef{Name: "note", Decl: "TEXT", NotNull: true, DefaultKind: db.TextDefault, Value: "it's new"})
	queries, err := conn.AlterTableSQL("items", def, "products", draft)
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
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		t.Fatal(err)
	}
	got, err := conn.Columns("products")
	if err != nil || !slices.Equal(got, []db.Column{{Name: "b", Decl: "TEXT"}, {Name: "A", Decl: "INTEGER"}, {Name: "__NSQL_column", Decl: "TEXT"}, {Name: "g", Decl: "INT", Generated: true}, {Name: "note", Decl: "TEXT"}}) {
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
	restored, err := conn.Columns("items")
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
	if err := conn.ApplyDDL(context.Background(), queries); err == nil {
		t.Fatal("expected table name collision")
	}
	restored, err = conn.Columns("items")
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
	if err := conn.ApplyDDL(context.Background(), queries); err != nil {
		restored, err = conn.Columns("items")
		if err != nil || !slices.Equal(restored, original) {
			t.Fatal(restored, err)
		}
	} else {
		edited, err := conn.Columns("products")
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
	original, err := conn.TableDef("t")
	if err != nil {
		t.Fatal(err)
	}
	for _, draft := range [][]db.ColumnDef{
		{{Name: "c"}, {Name: "C"}},
		{{Name: "a"}, {Name: "b"}, {Name: "A", Decl: "TEXT"}},
		{{Name: "a"}, {Name: "b"}, {Name: "c", Decl: "TEXT", Unique: true}},
		{{Name: "a"}},
	} {
		if _, err := conn.AlterTableSQL("t", original, "t", withExisting(original, draft)); err == nil {
			t.Fatal("accepted", draft)
		}
	}
	for _, tc := range []struct {
		table string
		draft []db.ColumnDef
		want  []string
	}{
		{"t", []db.ColumnDef{{Name: "a"}, {Name: "b"}}, nil},
		{"T", []db.ColumnDef{{Name: "b"}, {Name: "B2"}, {Name: "a", Decl: "TEXT"}}, []string{
			`ALTER TABLE main."t" RENAME COLUMN "b" TO "B2";`,
			`ALTER TABLE main."t" RENAME COLUMN "a" TO "b";`,
			`ALTER TABLE main."t" ADD COLUMN "a" TEXT;`,
			`ALTER TABLE main."t" RENAME TO "__nsql_table_";`,
			`ALTER TABLE main."__nsql_table_" RENAME TO "T";`,
		}},
	} {
		q, err := conn.AlterTableSQL("t", original, tc.table, withExisting(original, tc.draft))
		if err != nil || !slices.Equal(q, tc.want) {
			t.Fatal(q, err)
		}
		if len(q) > 0 {
			if err := conn.ApplyDDL(context.Background(), q); err != nil {
				t.Fatal(strings.Join(q, "\n"), err)
			}
		}
	}
}

// renamed copies a table definition with new names for its existing columns.
func renamed(def db.TableDef, names ...string) db.TableDef {
	def.Columns = slices.Clone(def.Columns)
	for i, name := range names {
		def.Columns[i].Name = name
	}
	return def
}

// withExisting keeps the original attributes of existing columns and only
// takes their names from draft.
func withExisting(def db.TableDef, draft []db.ColumnDef) db.TableDef {
	draft = slices.Clone(draft)
	for i := range min(len(draft), len(def.Columns)) {
		name := draft[i].Name
		draft[i] = def.Columns[i]
		draft[i].Name = name
	}
	return db.TableDef{Comment: def.Comment, Columns: draft}
}

func TestAlterTableDropColumns(t *testing.T) {
	conn := ddlTestConn(t)
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT, b INTEGER);
		INSERT INTO t VALUES (1, 'x', 2)`); err != nil {
		t.Fatal(err)
	}
	def, err := conn.TableDef("t")
	if err != nil {
		t.Fatal(err)
	}
	all := slices.Clone(def.Columns)
	for i := range all {
		all[i].Drop = true
	}
	if _, err := conn.AlterTableSQL("t", def, "t", db.TableDef{Columns: all}); err == nil {
		t.Fatal("dropped every column")
	}

	// Drop a and give b its name; the drop must run first.
	draft := renamed(def, "id", "a", "a")
	draft.Columns[1].Drop = true
	draft.Columns[2].Comment = "moved"
	q, err := conn.AlterTableSQL("t", def, "t", draft)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(q, `ALTER TABLE main."t" DROP COLUMN "a";`) || !slices.Equal(q[len(q)-2:], []string{
		`ALTER TABLE main."t" DROP COLUMN "a";`,
		`ALTER TABLE main."t" RENAME COLUMN "b" TO "a";`,
	}) {
		t.Fatalf("%q", q)
	}
	if err := conn.ApplyDDL(context.Background(), q); err != nil {
		t.Fatal(strings.Join(q, "\n"), err)
	}
	got, err := conn.TableDef("t")
	if err != nil || len(got.Columns) != 2 || got.Columns[1].Name != "a" || got.Columns[1].Comment != "moved" {
		t.Fatal(got, err)
	}
	var a int
	if err := conn.QueryRowContext(ctx, "SELECT a FROM t WHERE id=1").Scan(&a); err != nil || a != 2 {
		t.Fatal(a, err)
	}

	// SQLite refuses to drop the primary key; the whole group rolls back.
	draft = got
	draft.Columns = slices.Clone(got.Columns)
	draft.Columns[0].Drop = true
	q, err = conn.AlterTableSQL("t", got, "t", draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.ApplyDDL(context.Background(), q); err == nil {
		t.Fatal("dropped the primary key")
	}
	if after, _ := conn.TableDef("t"); !slices.Equal(after.Columns, got.Columns) {
		t.Fatal(after)
	}
}
