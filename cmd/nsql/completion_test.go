package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func completionWorkbench(t *testing.T, ddl string) *workbench {
	t.Helper()
	conn := ddlTestConn(t)
	if _, err := conn.ExecContext(context.Background(), ddl); err != nil {
		t.Fatal(err)
	}
	w := newTestWorkbench(conn, "", config{PageSize: 10})
	if err := w.refresh(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.result.close() })
	return w
}

func candidates(t *testing.T, w *workbench, marked string) (wordRange, []completionItem) {
	t.Helper()
	sql := strings.Replace(marked, "|", "", 1)
	cursor := strings.Index(marked, "|")
	if cursor < 0 {
		t.Fatal("missing cursor")
	}
	return completeSQL(sql, cursor, &w.catalog)
}

func TestCompletionContexts(t *testing.T) {
	w := completionWorkbench(t, `CREATE TABLE users(id INTEGER, name TEXT, display TEXT AS (upper(name)));
CREATE TABLE orders(id INTEGER, user_id INT, amount REAL);
CREATE TABLE "用户"("名 字" TEXT, "姓""氏" TEXT);
CREATE VIEW names AS SELECT name FROM users;`)
	for _, tc := range []struct {
		draft        string
		want, absent []string
	}{
		{"SE|", []string{"SELECT"}, []string{"users"}},
		{"SELECT * FR|", []string{"FROM"}, nil},
		{"SELECT * FROM us|", []string{"users"}, []string{"orders"}},
		{"SELECT * FROM |", []string{"users", "names"}, []string{"name"}},
		{"SELECT |", []string{"*", "DISTINCT", "COUNT"}, []string{"id", "users"}},
		{"SELECT o.| FROM users u JOIN orders o ON u.id=o.user_id", []string{"id", "user_id", "amount"}, []string{"name", "COUNT", "users"}},
		{"SELECT * FROM users JOIN |", []string{"users", "orders", "names"}, nil},
		{"SELECT * FROM users u JOIN orders o ON |", []string{"u.id", "o.id", "name", "amount", "CASE"}, []string{"id", "SUM"}},
		{"SELECT * FROM users u, orders o WHERE i|", []string{"u.id", "o.id"}, []string{"id"}},
		{"SELECT name AS label FROM users ORDER BY |", []string{"label", "name"}, nil},
		{"INSERT INTO users (|", []string{"name", "id"}, []string{"display", "users"}},
		{"UPDATE users SET |", []string{"name", "id"}, []string{"display", "amount"}},
		{"INSERT INTO users(name) VALUES (|", []string{"NULL", "CURRENT_TIMESTAMP", "COALESCE"}, []string{"users", "name"}},
		{"DELETE FROM users AS u WHERE u.|", []string{"id", "name"}, []string{"amount"}},
		{"WITH x AS (SELECT name AS label FROM users) SELECT x.| FROM x", []string{"label"}, []string{"name"}},
		{"WITH x(a,b) AS (SELECT id,name FROM users), y AS (SELECT x.* FROM x) SELECT y.| FROM y", []string{"a", "b"}, []string{"name"}},
		{"SELECT d.| FROM (SELECT u.name, u.id AS k FROM users u) d", []string{"name", "k"}, []string{"id", "display"}},
		{"SELECT * FROM users u WHERE EXISTS (SELECT u.| FROM orders u)", []string{"amount"}, []string{"name"}},
		{"SELECT * FROM users u WHERE EXISTS (SELECT coalesce(u.|,o.id) FROM orders o)", []string{"name", "display"}, []string{"amount"}},
		{"WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT seq.| FROM seq) SELECT * FROM seq", []string{"n"}, []string{"column1"}},
		{"WITH RECURSIVE seq AS (SELECT id AS n FROM users UNION ALL SELECT seq.| FROM seq) SELECT * FROM seq", []string{"n"}, []string{"id"}},
		{"WITH RECURSIVE seq AS (VALUES(1) UNION ALL SELECT seq.| FROM seq) SELECT * FROM seq", []string{"column1"}, nil},
		{"SELECT ';中' FROM orders u; SELECT u.| FROM 用户 u; SELECT id FROM users u", []string{"名 字", `姓"氏`}, []string{"id"}},
		{"SELECT x.| FROM main.users x", []string{"name", "display"}, nil},
		{"WITH b AS (SELECT * FROM a), a AS (SELECT name AS label FROM users) SELECT b.| FROM b", []string{"label"}, []string{"id"}},
		{"INSERT INTO users(name) SELECT | FROM orders", []string{"user_id", "amount"}, []string{"name", "display"}},
		{"UPDATE users SET name=coalesce(name, |)", []string{"display", "NULL"}, nil},
		{"SELECT d.| FROM (SELECT * FROM users JOIN orders USING(id)) d", []string{"id", "user_id", "amount"}, []string{"id:1"}},
		{"SELECT d.| FROM (SELECT * FROM users JOIN orders ON users.id=orders.user_id) d", []string{"id", "id:1", "user_id"}, nil},
		{"SELECT count(*) FR|", []string{"FROM"}, nil},
		{"SELECT * FROM users WHERE name = 'u.|'", nil, []string{"name", "WHERE", "FROM"}},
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
	for _, draft := range []string{"SELECT 'a''b|", "SELECT 'a | b'", "SELECT 1 -- FROM |", "SELECT /* | */", "SELECT /* 中 |", "SELECT x'01|ff'"} {
		if _, items := candidates(t, w, draft); len(items) != 0 {
			t.Errorf("%s: %v", draft, items)
		}
	}
	for _, tc := range []struct{ draft, want string }{
		{"SELECT u.na|me FROM users u", "SELECT u.name FROM users u"},
		{"SELECT u.名| FROM 用户 u", `SELECT u."名 字" FROM 用户 u`},
		{`SELECT u."姓""|氏" FROM 用户 u`, `SELECT u."姓""氏" FROM 用户 u`},
		{"SELECT u.[名| 字] FROM 用户 u", `SELECT u."名 字" FROM 用户 u`},
	} {
		word, items := candidates(t, w, tc.draft)
		sql := strings.Replace(tc.draft, "|", "", 1)
		if len(items) != 1 || sql[:word.start]+items[0].insert+sql[word.end:] != tc.want || items[0].decl != "TEXT" {
			t.Errorf("%s: range %v, items %v", tc.draft, word, items)
		}
	}
}

func TestCompletionJoinForeignKeys(t *testing.T) {
	w := completionWorkbench(t, `CREATE TABLE users(id INTEGER PRIMARY KEY, boss INT REFERENCES users(id));
CREATE TABLE orders(id INTEGER PRIMARY KEY, user_id INT REFERENCES users(id));
CREATE TABLE items(order_id INT REFERENCES orders, sku TEXT);
CREATE TABLE stock(sku TEXT, site INT, PRIMARY KEY(sku, site));
CREATE TABLE moves(sku TEXT, site INT, FOREIGN KEY(sku, site) REFERENCES stock(sku, site));`)
	fkLabels := func(draft string) []string {
		t.Helper()
		_, items := candidates(t, w, draft)
		var labels []string
		for _, item := range items {
			if item.kind == "外键" {
				labels = append(labels, item.label)
			}
		}
		return labels
	}
	for _, tc := range []struct {
		draft string
		want  []string
	}{
		{"SELECT * FROM users u JOIN orders o ON |", []string{"o.user_id = u.id"}},
		{"SELECT * FROM orders o JOIN users u ON |", []string{"u.id = o.user_id"}},
		{"SELECT * FROM orders JOIN users ON |", []string{"users.id = orders.user_id"}},
		{"SELECT * FROM users u JOIN orders o ON o|", []string{"o.user_id = u.id"}},
		{"SELECT * FROM users u JOIN orders o ON u|", nil},
		{"SELECT * FROM users u JOIN orders o ON o.user_id = u.id JOIN items i ON |", []string{"i.order_id = o.id"}},
		{"SELECT * FROM users u JOIN orders o ON | JOIN items i ON i.order_id = o.id", []string{"o.user_id = u.id"}},
		{"SELECT * FROM users u, items i LEFT JOIN orders o ON |", []string{"o.user_id = u.id", "o.id = i.order_id"}},
		{"SELECT * FROM moves m JOIN stock s ON |", []string{"s.sku = m.sku AND s.site = m.site"}},
		{"SELECT * FROM users a JOIN users b ON |", []string{"b.boss = a.id", "b.id = a.boss"}},
		{"SELECT * FROM users u JOIN orders o ON u.id = |", nil},
		{"SELECT * FROM users u JOIN orders o ON o.id > 0 AND |", nil},
		{"SELECT * FROM users u JOIN orders o WHERE |", nil},
		{"WITH x AS (SELECT * FROM users) SELECT * FROM x JOIN orders o ON |", nil},
		{"SELECT * FROM (SELECT * FROM users) d JOIN orders o ON |", nil},
		{"SELECT * FROM users u WHERE EXISTS (SELECT 1 FROM orders o JOIN items i ON |)", []string{"i.order_id = o.id"}},
	} {
		if got := fkLabels(tc.draft); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.draft, got, tc.want)
		}
	}
}

func TestCompletionSessionMetadata(t *testing.T) {
	a := completionWorkbench(t, "CREATE TABLE users(first TEXT UNIQUE); INSERT INTO users VALUES ('same')")
	b := completionWorkbench(t, "CREATE TABLE users(second INT)")
	check := func(w *workbench, name string) {
		t.Helper()
		_, items := candidates(t, w, "SELECT u.| FROM users u")
		if len(items) != 1 || items[0].label != name || items[0].source != "users" {
			t.Fatalf("columns: %v", items)
		}
		node := w.tree.GetCurrentNode()
		w.expand(node)
		if node.GetChildren()[0].GetReference().(columnNode).column.Name != name {
			t.Fatalf("tree: %s", node.GetChildren()[0].GetText())
		}
	}
	check(a, "first")
	check(b, "second")
	a.submit("BEGIN")
	a.submit("ALTER TABLE users RENAME COLUMN first TO changed")
	check(a, "changed")
	a.submit("ROLLBACK")
	check(a, "first")
	a.submit("BEGIN")
	a.submit("ALTER TABLE users RENAME COLUMN first TO changed")
	a.submit("INSERT OR ROLLBACK INTO users VALUES ('same')")
	if !strings.Contains(a.table.GetCell(0, 0).Text, "UNIQUE") {
		t.Fatal("missing execution error", a.table.GetCell(0, 0).Text)
	}
	check(a, "first")
	if _, err := sqlConn(a).ExecContext(context.Background(), "ALTER TABLE users RENAME COLUMN first TO refreshed"); err != nil {
		t.Fatal(err)
	}
	if err := a.refresh(true); err != nil {
		t.Fatal(err)
	}
	check(a, "refreshed")
	check(b, "second")
}

func TestCompletionTerminal(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	if _, err := sqlConn(w).ExecContext(context.Background(), "CREATE VIEW visitors AS SELECT name FROM users"); err != nil {
		t.Fatal(err)
	}
	w.app.QueueUpdateDraw(func() {
		if err := w.refresh(true); err != nil {
			t.Error(err)
		}
	})
	u.key(tcell.KeyTab)
	u.typeRunes("iSELECT * FROM ")
	u.sync(t)
	x, y, _, _ := w.input.GetInnerRect()
	r, _, bg, _ := u.screen.GetContent(x+len("SELECT * FROM "), y+1)
	_, background, _ := bg.Decompose()
	if r != ' ' || background != focusColor || !strings.Contains(u.row(y+1), "users  表") {
		t.Fatal("cursor menu:", u.row(y+1))
	}
	if !strings.Contains(u.row(y+2), "visitors  视图") {
		t.Fatal("views:", u.row(y+2))
	}
	u.typeRunes("u")
	u.sync(t)
	if len(w.completion.items) != 1 || strings.Contains(u.row(y+2), "visitors") {
		t.Fatal("filter:", u.row(y+2))
	}
	u.typeRunes("s")
	u.key(tcell.KeyTab)
	u.sync(t)
	if w.input.GetText() != "SELECT * FROM users" || !w.input.HasFocus() || len(w.completion.items) != 0 {
		t.Fatal(w.input.GetText(), w.panel)
	}
	u.key(tcell.KeyCtrlZ)
	u.sync(t)
	if w.input.GetText() != "SELECT * FROM us" {
		t.Fatal("undo:", w.input.GetText())
	}
	u.key(tcell.KeyCtrlSpace)
	u.key(tcell.KeyEsc) // Also leaves insert mode.
	u.typeRunes("A")
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.input.GetText() != "SELECT * FROM us\n" {
		t.Fatal("newline:", w.input.GetText())
	}
	u.key(tcell.KeyCtrlL)
	u.paste("SELECT u.me FROM users u")
	u.sync(t)
	u.w.app.QueueUpdateDraw(func() { w.input.Select(9, 9) })
	u.typeRunes("na")
	u.sync(t)
	if len(w.completion.items) != 1 || !strings.Contains(u.row(y+1), "name  列  users TEXT") {
		t.Fatal("filter:", w.input.GetText(), w.completion, u.row(y+1))
	}
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.input.GetText() != "SELECT u.name FROM users u" {
		t.Fatal("Enter:", w.input.GetText())
	}
	u.key(tcell.KeyCtrlSpace)
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.table.GetCell(1, 1).Text != "Ada" || len(w.completion.items) != 0 {
		t.Fatal("F5:", w.table.GetCell(0, 1).Text)
	}
	u.key(tcell.KeyCtrlL)
	u.typeRunes("SELECT ")
	u.key(tcell.KeyDown)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.input.GetText() != "SELECT DISTINCT" {
		t.Fatal("down:", w.input.GetText())
	}
	u.key(tcell.KeyCtrlL)
	u.key(tcell.KeyCtrlSpace)
	u.sync(t)
	if len(w.completion.items) != 0 {
		t.Fatal("selection:", w.completion)
	}
}

func TestCompletionWrappedCursor(t *testing.T) {
	u := newTerminalTest(t)
	u.key(tcell.KeyTab)
	// Force both line wrapping and vertical scrolling before the qualifier.
	u.paste("SELECT /*" + strings.Repeat("中文", 130) + "*/\n u FROM users u")
	u.sync(t)
	w := u.w
	pos := strings.Index(w.input.GetText(), "u FROM") + 1
	w.app.QueueUpdateDraw(func() { w.input.Select(pos, pos) })
	u.typeRunes("i.")
	u.sync(t)
	x, y, visible := u.screen.GetCursor()
	r, _, _, _ := u.screen.GetContent(x+1, y+1)
	if !visible || r != 'n' || !strings.Contains(u.row(y+1), "name  列  users TEXT") {
		t.Fatal("wrapped menu:", x, y, visible, u.row(y+1))
	}
}
