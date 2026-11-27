package sqlite

import (
	"nvim_sql/internal/db"

	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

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
	query, err := conn.CreateTableSQL(name, cols)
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
		if _, err := conn.CreateTableSQL(tc.table, tc.cols); err == nil {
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
	draft := []db.ColumnDef{{Name: "b"}, {Name: "A"}, {Name: "__NSQL_column"}, {Name: "g"},
		{Name: "note", Decl: "TEXT", NotNull: true, DefaultKind: db.TextDefault, Value: "it's new"}}
	queries, err := conn.AlterTableSQL("items", "products", original, draft)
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
	if err := conn.ApplyDDL(queries); err != nil {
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
	if err := conn.ApplyDDL(queries); err == nil {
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
	if err := conn.ApplyDDL(queries); err != nil {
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
	original := []db.Column{{Name: "a"}, {Name: "b"}}
	for _, draft := range [][]db.ColumnDef{
		{{Name: "c"}, {Name: "C"}},
		{{Name: "a"}, {Name: "b"}, {Name: "A", Decl: "TEXT"}},
		{{Name: "a"}, {Name: "b"}, {Name: "c", Decl: "TEXT", Unique: true}},
	} {
		if _, err := conn.AlterTableSQL("t", "t", original, draft); err == nil {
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
		q, err := conn.AlterTableSQL("t", tc.table, original, tc.draft)
		if err != nil || !slices.Equal(q, tc.want) {
			t.Fatal(q, err)
		}
		if len(q) > 0 {
			if err := conn.ApplyDDL(q); err != nil {
				t.Fatal(strings.Join(q, "\n"), err)
			}
		}
	}
}
