package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/internal/db/sqlite"
)

func previewFixture(t *testing.T, count int) (*workbench, *sqlite.Conn) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "preview.db")
	conn := openTestDB(t, path)
	execRowsSQL(t, conn, "CREATE TABLE items(id INTEGER PRIMARY KEY, value TEXT)")
	if count > 0 {
		execRowsSQL(t, conn, fmt.Sprintf("WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<%d) INSERT INTO items SELECT n, 'v'||n FROM seq", count))
	}
	w := newTestWorkbench(conn, "", config{PageSize: 100})
	if err := w.refresh(true); err != nil {
		t.Fatal(err)
	}
	w.previewNode(w.tree.GetCurrentNode())
	return w, openTestDB(t, path)
}

func TestTreePreviewPages(t *testing.T) {
	w, other := previewFixture(t, 205)
	check := func(first, last int) {
		t.Helper()
		if w.result == nil || w.result.rows != nil || len(w.result.data) != last-first+1 || w.start != first-1 {
			t.Fatalf("page %d–%d: %s", first, last, w.pageInfo)
		}
		for i := range w.pageRows {
			want := strconv.Itoa(first + i)
			if w.table.GetCell(i+1, 0).Text != want || w.table.GetCell(i+1, 1).Text != want {
				t.Fatalf("row %d: missing id %s", i, want)
			}
		}
		want := fmt.Sprintf(" ORDER BY \"id\" LIMIT %d OFFSET %d", w.cfg.PageSize, first-1)
		if lastSQL := w.history[len(w.history)-1].query; !strings.HasSuffix(lastSQL, want) {
			t.Fatalf("query %q, want suffix %q", lastSQL, want)
		}
	}
	check(1, 100)
	moveTestPage(w, 1)
	check(101, 200)
	execRowsSQL(t, other, "UPDATE items SET value='fresh' WHERE id=5")
	data, _, err := w.exportData(context.Background(), "items")
	if err != nil || len(data.rows) != 205 || data.rows[4][1] != "fresh" || data.rows[204][0] != int64(205) || strings.Contains(data.query, "LIMIT") || w.start != 100 {
		t.Fatalf("export: %d rows, query %q, offset %d, err %v", len(data.rows), data.query, w.start, err)
	}
	moveTestPage(w, 1)
	check(201, 205)
	h := len(w.history)
	if moveTestPage(w, 1) || h != len(w.history) {
		t.Fatal("queried past short final page")
	}
	moveTestPage(w, -1)
	check(101, 200)
	moveTestPage(w, -1)
	check(1, 100)
	if got := w.table.GetCell(5, 2).Text; got != "fresh" {
		t.Fatal(got)
	}
	moveTestPage(w, 1)
	w.pageSizeForm()
	field := w.app.GetFocus().(*tview.InputField)
	field.SetText("25")
	field.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, 0), func(p tview.Primitive) { w.app.SetFocus(p) })
	check(1, 25)
}

func TestTreePreviewBoundaries(t *testing.T) {
	for _, n := range []int{0, 100} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			w, _ := previewFixture(t, n)
			before := w.result
			if len(w.pageRows) != n || w.table.GetCell(0, 1).Text != "id" || moveTestPage(w, 1) || w.result != before || w.start != 0 {
				t.Fatal(w.pageInfo)
			}
			if n == 0 && len(w.history) != 1 || n == 100 && (len(w.history) != 2 || !strings.HasSuffix(w.history[1].query, "LIMIT 100 OFFSET 100")) {
				t.Fatal(w.history)
			}
		})
	}
}

func TestTreePreviewDraftIdentity(t *testing.T) {
	w, other := previewFixture(t, 205)
	d := w.result.edit
	if err := d.Set(99, 1, "draft"); err != nil {
		t.Fatal(err)
	}
	moveTestPage(w, 1)
	execRowsSQL(t, other, "INSERT INTO items VALUES(0, 'new'); UPDATE items SET value='changed' WHERE id=100")
	moveTestPage(w, -1)
	if w.result.cellValue(99, 1) != "v99" || len(d.ByRow) != 0 {
		t.Fatal("draft moved to a different record")
	}
	moveTestPage(w, 1)
	if w.result.cellValue(0, 0) != "100" || w.result.cellValue(0, 1) != "draft" || d.Changes[0].Original[1] != "v100" {
		t.Fatal("draft did not follow id 100")
	}
	if err := w.rowEditor().ApplyRows(context.Background(), d, d.Batch()); err == nil {
		t.Fatal("stale draft applied")
	}
	old := w.result
	execRowsSQL(t, other, "DROP TABLE items")
	if moveTestPage(w, -1) || w.result != old || w.start != 100 || !w.history[len(w.history)-1].failed || w.result.cellValue(0, 1) != "draft" {
		t.Fatal("failed query replaced current page or draft")
	}
}

func TestTreePreviewCopyUsesDisplayedValues(t *testing.T) {
	t.Setenv("NVIM", "")
	w, other := previewFixture(t, 205)
	w.screen = tcell.NewSimulationScreen("UTF-8")
	if err := w.screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer w.screen.Fini()
	w.table.Select(100, 2)
	w.resultKey(tcell.NewEventKey(tcell.KeyRune, 'v', 0))
	w.resultKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	execRowsSQL(t, other, "UPDATE items SET value='changed' WHERE id=100")
	w.resultKey(tcell.NewEventKey(tcell.KeyRune, 'y', 0))
	if got := string(w.screen.(tcell.SimulationScreen).GetClipboardData()); got != "v100\nv101" {
		t.Fatal(got)
	}
}

func TestTreePreviewOrdering(t *testing.T) {
	conn := ddlTestConn(t)
	for _, tc := range []struct{ name, kind, ddl, order string }{
		{"pairs", "table", "CREATE TABLE pairs(a,b, PRIMARY KEY(b,a))", " ORDER BY \"b\" COLLATE \"BINARY\", \"a\" COLLATE \"BINARY\""},
		{"names", "table", "CREATE TABLE names(a NOT NULL,b); CREATE UNIQUE INDEX good ON names(a COLLATE NOCASE); CREATE UNIQUE INDEX nullable ON names(b)", " ORDER BY \"a\" COLLATE \"NOCASE\""},
		{"plain", "table", "CREATE TABLE plain(n UNIQUE)", ""},
		{"v", "view", "CREATE VIEW v AS SELECT * FROM pairs", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execRowsSQL(t, conn, tc.ddl)
			q, err := conn.PreviewQuery(context.Background(), db.Relation{Name: tc.name, Kind: tc.kind})
			if err != nil || q != "SELECT * FROM main."+conn.QuoteIdent(tc.name)+tc.order {
				t.Fatal(q, err)
			}
			page, err := startQuery(context.Background(), conn, q+" LIMIT 1 OFFSET 0")
			if err != nil {
				t.Fatal(err)
			}
			defer page.close()
			if tc.kind == "table" && page.edit == nil {
				t.Fatal("ordered preview is read-only")
			}
		})
	}
}

func TestTreePreviewViewExport(t *testing.T) {
	w, other := previewFixture(t, 205)
	execRowsSQL(t, other, "CREATE VIEW listed AS SELECT id FROM items ORDER BY id DESC")
	w.previewNode(tview.NewTreeNode("listed").SetReference(db.Relation{Name: "listed", Kind: "view"}))
	if w.result.edit != nil || !moveTestPage(w, 1) || w.result.cellValue(0, 0) != "105" {
		t.Fatal(w.pageInfo)
	}
	data, _, err := w.exportData(context.Background(), "listed")
	if err != nil || len(data.rows) != 205 || data.rows[0][0] != int64(205) || data.rows[204][0] != int64(1) {
		t.Fatal(len(data.rows), err)
	}
}

func TestServerPreviewPaging(t *testing.T) {
	for _, driver := range []string{"mysql", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			var conn db.Conn
			if driver == "mysql" {
				conn, _ = mysqlTestConn(t)
			} else {
				conn = postgresTestConn(t)
			}
			w := newTestWorkbench(conn, "", config{PageSize: 2})
			w.submit("CREATE TABLE pairs(a INTEGER, b INTEGER, PRIMARY KEY(b,a))")
			w.submit("INSERT INTO pairs VALUES(1,2),(3,1),(2,1)")
			w.previewNode(tview.NewTreeNode("pairs").SetReference(db.Relation{Name: "pairs", Kind: "table"}))
			want := fmt.Sprintf(" ORDER BY %s, %s LIMIT 2 OFFSET 0", conn.QuoteIdent("b"), conn.QuoteIdent("a"))
			if w.result == nil || w.result.edit == nil || !strings.HasSuffix(w.result.query, want) || w.result.cellValue(0, 0) != "2" || !moveTestPage(w, 1) || w.result.cellValue(0, 0) != "1" {
				t.Fatal(w.history)
			}
		})
	}
}

func moveTestPage(w *workbench, direction int) bool {
	moved := false
	w.changePage(direction, func() { moved = true })
	return moved
}
