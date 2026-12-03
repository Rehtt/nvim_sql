package main

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	ast "github.com/rqlite/sql"
)

type scanned struct {
	k    ast.Token
	text string
}

func scanAll(d sqlDialect, sql string) []scanned {
	var out []scanned
	d.scan(sql, func(k ast.Token, _ string, start, end int) bool {
		out = append(out, scanned{k, sql[start:end]})
		return true
	})
	return out
}

func TestMySQLDialectScan(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []scanned
	}{
		{"SELECT a # c; x\nFROM t", []scanned{{ast.SELECT, "SELECT"}, {ast.IDENT, "a"}, {ast.COMMENT, "# c; x"}, {ast.FROM, "FROM"}, {ast.IDENT, "t"}}},
		{`SELECT 'a\'b', "c""d"`, []scanned{{ast.SELECT, "SELECT"}, {ast.STRING, `'a\'b'`}, {ast.COMMA, ","}, {ast.STRING, `"c""d"`}}},
		{"SELECT `名 字`.`a``b` -- x", []scanned{{ast.SELECT, "SELECT"}, {ast.BIDENT, "`名 字`"}, {ast.DOT, "."}, {ast.BIDENT, "`a``b`"}, {ast.COMMENT, "-- x"}}},
		{"x'01' /* a */ 1.5 <> 2", []scanned{{ast.BLOB, "x'01'"}, {ast.COMMENT, "/* a */"}, {ast.FLOAT, "1.5"}, {ast.NE, "<>"}, {ast.INTEGER, "2"}}},
		{"user名 x", []scanned{{ast.IDENT, "user名"}, {ast.IDENT, "x"}}},
		{"SELECT 1 # c\nFROM t", []scanned{{ast.SELECT, "SELECT"}, {ast.INTEGER, "1"}, {ast.COMMENT, "# c"}, {ast.FROM, "FROM"}, {ast.IDENT, "t"}}},
		{"-- c\r\nx", []scanned{{ast.COMMENT, "-- c"}, {ast.IDENT, "x"}}},
		{"SELECT 'abc", []scanned{{ast.SELECT, "SELECT"}, {ast.ILLEGAL, "'abc"}}},
		{"SELECT \"abc", []scanned{{ast.SELECT, "SELECT"}, {ast.ILLEGAL, `"abc`}}},
		{"SELECT /* abc", []scanned{{ast.SELECT, "SELECT"}, {ast.COMMENT, "/* abc"}}},
	} {
		if got := scanAll(mysqlDialect{}, tc.sql); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %v\nwant %v", tc.sql, got, tc.want)
		}
	}
}

func TestMySQLDialectHelpers(t *testing.T) {
	d := mysqlDialect{}
	for name, want := range map[string]bool{"users": true, "id": true, "name": true, "status": true, "名字": false, "a b": false, "select": false, "Order": false, "1a": false, "a`b": false, "": false} {
		if got := d.plainIdent(name); got != want {
			t.Errorf("plainIdent(%q) = %v", name, got)
		}
	}
	for raw, want := range map[string]resultColumn{
		"u.name AS n": {qualifier: "u", name: "name", alias: "n"},
		"`id`":        {name: "id"},
		"t.*":         {qualifier: "t", star: true},
		"*":           {star: true},
		"count(*) c":  {alias: "c"},
	} {
		got, ok := d.resultColumn(raw)
		if !ok || got != want {
			t.Errorf("resultColumn(%q) = %+v %v, want %+v", raw, got, ok, want)
		}
	}
}

func TestMySQLSplitStatements(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{`SELECT 'a;b\';'; SELECT 2;`, []string{`SELECT 'a;b\';';`, "SELECT 2;"}},
		{"SELECT 1; # x; y\nSELECT 2", []string{"SELECT 1;", "SELECT 2"}},
		{"SELECT \"a;b\"; SELECT `c;d`", []string{`SELECT "a;b";`, "SELECT `c;d`"}},
	} {
		var got []string
		for _, s := range splitStatements(mysqlDialect{}, tc.sql) {
			got = append(got, tc.sql[s.start:s.end])
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.sql, got, tc.want)
		}
	}
}

func TestMySQLCompletionContexts(t *testing.T) {
	conn, database := mysqlTestConn(t)
	for _, q := range []string{
		"CREATE TABLE users(id INT, name VARCHAR(20), display VARCHAR(20) AS (upper(name)))",
		"CREATE TABLE orders(id INT, user_id INT, amount DOUBLE)",
		"CREATE TABLE `用户`(`名 字` TEXT, `a``b` TEXT)",
		"CREATE VIEW names AS SELECT name FROM users",
		"CREATE TABLE teams(id INT, code INT, PRIMARY KEY(id, code))",
		"CREATE TABLE members(team INT, code INT, FOREIGN KEY(team, code) REFERENCES teams(id, code))",
	} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	w := newTestWorkbench(conn, "", config{PageSize: 10})
	if err := w.refresh(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.result.close() })
	for _, tc := range []struct {
		draft        string
		want, absent []string
	}{
		{"SE|", []string{"SELECT"}, []string{"users", "SHOW"}},
		{"SH|", []string{"SHOW"}, []string{"SELECT"}},
		{"P|", nil, []string{"PRAGMA"}},
		{"SELECT * FROM us|", []string{"users"}, []string{"orders"}},
		{"SELECT * FROM |", []string{"users", "orders", "names"}, []string{"name"}},
		{"SELECT |", []string{"*", "IFNULL", "COUNT"}, []string{"users"}},
		{"SELECT o.| FROM users u JOIN orders o ON u.id=o.user_id", []string{"id", "user_id", "amount"}, []string{"name"}},
		{"SELECT u.| FROM `用户` u", []string{"名 字", "a`b"}, []string{"id"}},
		{"SELECT x.| FROM " + database + ".users x", []string{"name", "display"}, []string{"amount"}},
		{"SELECT x.| FROM `" + database + "`.users x", []string{"name"}, nil},
		{"SELECT * FROM " + database + ".|", []string{"users", "orders"}, nil},
		{"SELECT u.名| FROM `用户` u", []string{"名 字"}, nil},
		{"SELECT * FROM users u JOIN orders o ON |", []string{"u.id", "o.id", "name", "amount"}, []string{"id"}},
		{"SELECT * FROM users LIMIT 1, |", nil, []string{"users"}},
		{"SELECT * FROM teams t JOIN members m ON |", []string{"m.team = t.id AND m.code = t.code"}, nil},
		{"SELECT * FROM members m JOIN teams t ON |", []string{"t.id = m.team AND t.code = m.code"}, nil},
		{"SELECT name AS label FROM users ORDER BY |", []string{"label", "name"}, nil},
		{"SELECT d.| FROM (SELECT * FROM users JOIN orders ON users.id=orders.user_id) d", []string{"id", "user_id"}, []string{"id:1"}},
		{"WITH x AS (SELECT name AS label FROM users) SELECT x.| FROM x", []string{"label"}, []string{"name"}},
		{"INSERT INTO users (|", []string{"name", "id"}, []string{"display", "users"}},
		{"INSERT |", []string{"INTO", "IGNORE"}, []string{"OR"}},
		{"SELECT 1; SELECT u.| FROM users u", []string{"name"}, []string{"amount"}},
		// 注释、字符串内不提示；反斜杠不会提前结束字符串。
		{`SELECT 'a\'| FROM users`, nil, []string{"users", "name"}},
		{"SELECT * FROM users WHERE name = \"u.|\"", nil, []string{"name", "WHERE"}},
		{"SELECT 1 # FROM |", nil, []string{"users"}},
		{"SELECT 1 # x\nFROM |", []string{"users"}, nil},
		{"-- 注释\n|", []string{"SELECT"}, nil},
		{"SELECT * FROM users # x\n|", []string{"WHERE"}, nil},
		{"SELECT * FROM users # x|", nil, []string{"WHERE"}},
	} {
		t.Run(tc.draft, func(t *testing.T) {
			_, items := candidates(t, w, tc.draft)
			var labels []string
			for _, item := range items {
				labels = append(labels, item.label)
			}
			for _, s := range tc.want {
				if !slices.Contains(labels, s) {
					t.Errorf("missing %q in %v", s, labels)
				}
			}
			for _, s := range tc.absent {
				if slices.Contains(labels, s) {
					t.Errorf("unexpected %q in %v", s, labels)
				}
			}
		})
	}
	// 接受候选时按需用反引号引用。
	for _, tc := range []struct{ draft, want string }{
		{"SELECT u.名| FROM `用户` u", "SELECT u.`名 字` FROM `用户` u"},
		{"SELECT u.`a``|` FROM `用户` u", "SELECT u.`a``b` FROM `用户` u"},
		{"SELECT u.na| FROM users u", "SELECT u.name FROM users u"},
		{"SELECT o.us| FROM orders o", "SELECT o.user_id FROM orders o"},
	} {
		word, items := candidates(t, w, tc.draft)
		sql := strings.Replace(tc.draft, "|", "", 1)
		if len(items) != 1 || sql[:word.start]+items[0].insert+sql[word.end:] != tc.want {
			t.Errorf("%s: range %v, items %v", tc.draft, word, items)
		}
	}
}

func TestPostgresDialectScan(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []scanned
	}{
		{`SELECT "Ab""c", a::int`, []scanned{{ast.SELECT, "SELECT"}, {ast.QIDENT, `"Ab""c"`}, {ast.COMMA, ","}, {ast.IDENT, "a"}, {ast.ILLEGAL, "::"}, {ast.IDENT, "int"}}},
		{`SELECT E'x\'y', $$a;b$$, $t$x$t$`, []scanned{{ast.SELECT, "SELECT"}, {ast.STRING, `E'x\'y'`}, {ast.COMMA, ","}, {ast.STRING, "$$a;b$$"}, {ast.COMMA, ","}, {ast.STRING, "$t$x$t$"}}},
		{"x /* a /* b */ c */ -- t\n$1 1.5 <= 2 <> 3", []scanned{{ast.IDENT, "x"}, {ast.COMMENT, "/* a /* b */ c */"}, {ast.COMMENT, "-- t"}, {ast.BIND, "$1"}, {ast.FLOAT, "1.5"}, {ast.LE, "<="}, {ast.INTEGER, "2"}, {ast.NE, "<>"}, {ast.INTEGER, "3"}}},
		{"a->>'k' || b", []scanned{{ast.IDENT, "a"}, {ast.JSON_EXTRACT_SQL, "->>"}, {ast.STRING, "'k'"}, {ast.CONCAT, "||"}, {ast.IDENT, "b"}}},
		{"SELECT 数据 FROM 表", []scanned{{ast.SELECT, "SELECT"}, {ast.IDENT, "数据"}, {ast.FROM, "FROM"}, {ast.IDENT, "表"}}},
		{"SELECT 'abc", []scanned{{ast.SELECT, "SELECT"}, {ast.ILLEGAL, "'abc"}}},
		{`SELECT "abc`, []scanned{{ast.SELECT, "SELECT"}, {ast.ILLEGAL, `"abc`}}},
		{"SELECT $$abc; x", []scanned{{ast.SELECT, "SELECT"}, {ast.ILLEGAL, "$$abc; x"}}},
		{"SELECT /* abc", []scanned{{ast.SELECT, "SELECT"}, {ast.COMMENT, "/* abc"}}},
		{"SELECT E'abc", []scanned{{ast.SELECT, "SELECT"}, {ast.ILLEGAL, "E'abc"}}},
	} {
		if got := scanAll(pgDialect{}, tc.sql); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %v\nwant %v", tc.sql, got, tc.want)
		}
	}
	// 引号标识符的名字是解码后的。
	pgDialect{}.scan(`"a""b"`, func(k ast.Token, lit string, _, _ int) bool {
		if k != ast.QIDENT || lit != `a"b` {
			t.Errorf("quoted ident %v %q", k, lit)
		}
		return true
	})
}

func TestPostgresDialectHelpers(t *testing.T) {
	d := pgDialect{}
	for name, want := range map[string]bool{"users": true, "id": true, "name": true, "status": true, "Users": false, "名字": false,
		"a b": false, "select": false, "order": false, "user": false, "1a": false, "a\"b": false, "": false} {
		if got := d.plainIdent(name); got != want {
			t.Errorf("plainIdent(%q) = %v", name, got)
		}
	}
	for raw, want := range map[string]resultColumn{
		"u.name AS n":  {qualifier: "u", name: "name", alias: "n"},
		`"Id"`:         {name: "Id"},
		"t.*":          {qualifier: "t", star: true},
		"*":            {star: true},
		"count(*) c":   {alias: "c"},
		"s.t.col":      {qualifier: "t", name: "col"},
		"a::text AS b": {alias: "b"},
	} {
		got, ok := d.resultColumn(raw)
		if !ok || got != want {
			t.Errorf("resultColumn(%q) = %+v %v, want %+v", raw, got, ok, want)
		}
	}
}

func TestPostgresSplitStatements(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{`SELECT 'a;b'; SELECT 2;`, []string{`SELECT 'a;b';`, "SELECT 2;"}},
		{"CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql; SELECT 1", []string{"CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql;", "SELECT 1"}},
		{"SELECT 1; -- x; y\nSELECT 2", []string{"SELECT 1;", "SELECT 2"}},
		{`SELECT "a;b"; SELECT 3`, []string{`SELECT "a;b";`, "SELECT 3"}},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END; SELECT 3",
			[]string{"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END;", "SELECT 3"}},
		{"CREATE OR REPLACE PROCEDURE p() begin atomic INSERT INTO t VALUES (1); END", []string{"CREATE OR REPLACE PROCEDURE p() begin atomic INSERT INTO t VALUES (1); END"}},
		{"BEGIN; SELECT 1; END", []string{"BEGIN;", "SELECT 1;", "END"}},
	} {
		var got []string
		for _, s := range splitStatements(pgDialect{}, tc.sql) {
			got = append(got, tc.sql[s.start:s.end])
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.sql, got, tc.want)
		}
	}
}

func TestPostgresCompletionContexts(t *testing.T) {
	conn := postgresTestConn(t)
	for _, q := range []string{
		"CREATE TABLE users(id int, name text, \"Display Name\" text)",
		"CREATE TABLE orders(id int, user_id int, amount double precision)",
		`CREATE TABLE "Mixed"(id int, "Col" text)`,
		"CREATE VIEW names AS SELECT name FROM users",
		"CREATE TABLE \"order\"(id int)",
		`CREATE TABLE teams(id int, code int, PRIMARY KEY(id, code))`,
		`CREATE TABLE "Members"("Team" int, code int, FOREIGN KEY("Team", code) REFERENCES teams(id, code))`,
	} {
		cur, err := conn.Query(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		cur.Close()
	}
	w := newTestWorkbench(conn, "", config{PageSize: 10})
	if err := w.refresh(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.result.close() })
	for _, tc := range []struct {
		draft        string
		want, absent []string
	}{
		{"SE|", []string{"SELECT"}, []string{"users", "SHOW:"}},
		{"SELECT * FROM us|", []string{"users"}, []string{"orders"}},
		{"SELECT * FROM |", []string{"users", "orders", "names", "Mixed"}, []string{"name"}},
		{"SELECT |", []string{"*", "NOW", "COUNT"}, []string{"users"}},
		{"SELECT o.| FROM users u JOIN orders o ON u.id=o.user_id", []string{"id", "user_id", "amount"}, []string{"name"}},
		{"SELECT u.| FROM users AS u", []string{"id", "name", "Display Name"}, []string{"amount"}},
		{"SELECT x.| FROM public.users x", []string{"name"}, []string{"amount"}},
		{"SELECT * FROM public.|", []string{"users", "orders"}, nil},
		{"SELECT m.| FROM \"Mixed\" m", []string{"Col", "id"}, nil},
		{"SELECT \"u\".| FROM users \"u\"", []string{"name"}, nil},
		{"SELECT name::text, u.| FROM users u", []string{"id"}, nil},
		{"SELECT * FROM users u JOIN orders o ON |", []string{"u.id", "o.id", "name", "amount"}, []string{"id"}},
		{`SELECT * FROM teams t JOIN "Members" m ON |`, []string{`m."Team" = t.id AND m.code = t.code`}, nil},
		{"WITH x AS (SELECT name AS label FROM users) SELECT x.| FROM x", []string{"label"}, []string{"name"}},
		{"INSERT INTO users (|", []string{"name", "id"}, []string{"users"}},
		{"INSERT |", []string{"INTO"}, []string{"IGNORE", "OR"}},
		{"SELECT 1; SELECT u.| FROM users u", []string{"name"}, []string{"amount"}},
		// 注释、字符串、美元引号内不提示。
		{"SELECT 'a|", nil, []string{"users"}},
		{"SELECT $$ FROM |", nil, []string{"users"}},
		{"SELECT $$ x $$ FROM |", []string{"users"}, nil},
		{"SELECT 1 -- FROM |", nil, []string{"users"}},
		{"SELECT 1 /* a /* b */ FROM |", nil, []string{"users"}},
		{"SELECT 1 /* a /* b */ */ FROM |", []string{"users"}, nil},
		{"SELECT * FROM users WHERE name = 'u.|'", nil, []string{"name", "WHERE"}},
	} {
		t.Run(tc.draft, func(t *testing.T) {
			_, items := candidates(t, w, tc.draft)
			var labels []string
			for _, item := range items {
				labels = append(labels, item.label)
			}
			for _, s := range tc.want {
				if !slices.Contains(labels, s) {
					t.Errorf("missing %q in %v", s, labels)
				}
			}
			for _, s := range tc.absent {
				if slices.Contains(labels, s) {
					t.Errorf("unexpected %q in %v", s, labels)
				}
			}
		})
	}
	// 接受候选时，大写名字和保留字加双引号，普通小写名字不加。
	for _, tc := range []struct{ draft, want string }{
		{"SELECT u.Disp| FROM users u", `SELECT u."Display Name" FROM users u`},
		{"SELECT u.na| FROM users u", "SELECT u.name FROM users u"},
		{"SELECT * FROM Mix|", `SELECT * FROM "Mixed"`},
		{"SELECT * FROM orders|", `SELECT * FROM orders`},
	} {
		word, items := candidates(t, w, tc.draft)
		sql := strings.Replace(tc.draft, "|", "", 1)
		if len(items) < 1 || sql[:word.start]+items[0].insert+sql[word.end:] != tc.want {
			t.Errorf("%s: range %v, items %v", tc.draft, word, items)
		}
	}
	_, items := candidates(t, w, "SELECT * FROM or|")
	if i := slices.IndexFunc(items, func(it completionItem) bool { return it.label == "order" }); i < 0 || items[i].insert != `"order"` {
		t.Errorf("reserved table name should be quoted: %v", items)
	}
}
