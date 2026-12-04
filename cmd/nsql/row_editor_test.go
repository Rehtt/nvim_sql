package main

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (u *terminalTest) editCell(value string) {
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyCtrlU)
	u.paste(value)
	u.key(tcell.KeyEnter)
}
func (u *terminalTest) applyPreview(t *testing.T) {
	t.Helper()
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.sync(t)
}
func TestWorkbenchRowDraft(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	// Tree preview and typed SQL share the editor. This table has a UNIQUE fallback.
	execRowsSQL(t, sqlConn(w), "CREATE UNIQUE INDEX names ON users(name)")
	u.key(tcell.KeyEnter)
	u.editCell("Ann")
	u.editCell("Amy")
	u.sync(t)
	d := w.result.edit
	if len(d.Changes) != 1 || d.Changes[0].Values[0] != "Amy" || !strings.Contains(w.table.GetCell(1, 1).Text, "修改") {
		t.Fatal(d.Changes, w.table.GetCell(1, 1))
	}
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyCtrlU)
	u.paste("cancelled")
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyDelete)
	u.key(tcell.KeyDelete)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyBacktab)
	u.sync(t)
	if d.Changes[0].Deleted || d.Changes[0].Values[0] != "Amy" {
		t.Fatal(d.Changes[0])
	}
	u.typeRunes("p")
	u.key(tcell.KeyEsc)
	u.sync(t)
	if w.result.edit != d || w.result.rows != nil || !w.table.HasFocus() {
		t.Fatal("preview lost its draft, retained a cursor or lost focus")
	}
	u.key(tcell.KeyPgDn)
	u.key(tcell.KeyDelete)
	u.typeRunes("n")
	u.editCell("scratch")
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.table.GetCell(1, 0).Text != "2" || w.table.GetCell(2, 0).Text != "+" {
		t.Fatalf("row numbers for deleted row and new draft: %q, %q", w.table.GetCell(1, 0).Text, w.table.GetCell(2, 0).Text)
	}
	if len(d.Changes) != 3 || !strings.Contains(w.table.GetCell(2, 1).Text, "scratch") {
		t.Fatal(d.Changes, w.table.GetCell(2, 1))
	}
	u.key(tcell.KeyDelete)
	u.key(tcell.KeyPgUp)
	u.typeRunes("q")
	u.sync(t)
	if w.dialog == nil || w.dialog.form.GetButtonCount() != 3 {
		t.Fatal("missing leave confirmation")
	}
	u.key(tcell.KeyEnter)
	u.sync(t)
	if !w.table.HasFocus() || w.start != 0 || len(d.Changes) != 2 {
		t.Fatal(w.panel, w.start, d.Changes)
	}
	u.typeRunes("p")
	u.sync(t)
	view := w.dialog.frame.GetItem(0).(*tview.Flex).GetItem(0).(*tview.TextView)
	got := view.GetText(false)
	if !strings.HasPrefix(got, "DELETE ") || !strings.Contains(got, `= 'Grace';`) || strings.Count(got, "UPDATE ") != 1 || !strings.Contains(got, `SET "name" = 'Amy' WHERE "name" COLLATE "BINARY" = 'Ada'`) {
		t.Fatal(got)
	}
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM users WHERE name='Amy'", "0")
	u.applyPreview(t)
	if w.dialog != nil || len(w.result.edit.Changes) != 0 || w.table.GetCell(1, 1).Text != "Amy" {
		t.Fatal(w.dialog, w.table.GetCell(1, 1))
	}
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM users", "2")
}

func TestWorkbenchNewRowFromEmptyProjection(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), `CREATE TABLE items(id INTEGER PRIMARY KEY,n TEXT NOT NULL,hidden BLOB,d TEXT DEFAULT 'ok',g AS (upper(n)))`)
	u.key(tcell.KeyTab)
	u.paste("SELECT n AS label, upper(n) FROM items WHERE n LIKE 'a%' ORDER BY n")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	u.typeRunes("n")
	u.sync(t)
	grid := w.app.GetFocus().(*tview.Table)
	if grid.GetRowCount() != 5 || grid.GetCell(3, 0).Text != "hidden" {
		t.Fatal("new row fields", grid.GetRowCount())
	}
	u.key(tcell.KeyDown)
	u.editCell("apple")
	u.key(tcell.KeyDown)
	u.editCell("0f1")
	u.sync(t)
	if !strings.Contains(w.dialog.status.GetText(false), "十六进制") {
		t.Fatal("expected BLOB validation")
	}
	u.key(tcell.KeyCtrlU)
	u.typeRunes("00ff")
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyF5)
	u.typeRunes("p")
	u.applyPreview(t)
	if w.dialog != nil || w.table.GetCell(1, 1).Text != "apple" || w.table.GetCell(1, 2).Text != "APPLE" {
		t.Fatal(w.table.GetCell(1, 1), w.dialog)
	}
	checkScalar(t, sqlConn(w), "SELECT d||':'||hex(hidden) FROM items", "ok:00FF")
	u.key(tcell.KeyEnter)
	u.sync(t)
	if !strings.Contains(w.footer.GetText(false), "id 加入查询") {
		t.Fatal(w.footer.GetText(false))
	}
	u.key(tcell.KeyDelete)
	u.sync(t)
	if !strings.Contains(w.footer.GetText(false), "id 加入查询") {
		t.Fatal(w.footer.GetText(false))
	}
}

func TestWorkbenchLeaveRowActions(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE UNIQUE INDEX names ON users(name)")
	u.key(tcell.KeyEnter)
	u.editCell("Ann")
	u.key(tcell.KeyBacktab)
	u.paste("SELECT name, upper(name) FROM users WHERE name LIKE 'A%'")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if !strings.Contains(w.dialog.frame.GetTitle(), "SQL 预览") {
		t.Fatal(w.dialog.frame.GetTitle())
	}
	u.applyPreview(t)
	if w.dialog != nil || w.source != "查询结果" || w.table.GetCell(1, 2).Text != "ANN" {
		t.Fatal(w.source, w.table.GetCell(1, 2))
	}
	u.key(tcell.KeyTab)
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if !strings.Contains(w.footer.GetText(false), "只读") {
		t.Fatal(w.footer.GetText(false))
	}
	u.key(tcell.KeyLeft)
	u.editCell("Beth")
	u.typeRunes("u")
	u.sync(t)
	if n := len(w.result.edit.Changes); n != 0 {
		t.Fatal(n)
	}
	u.editCell("Beth")
	u.key(tcell.KeyTab) // Result → history → tree.
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyLeft)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.dialog != nil || w.source != "预览 · users" || w.table.GetCell(1, 1).Text != "Ann" {
		t.Fatal(w.source, w.dialog)
	}
	// Opening a schema form preserves rows. Applying its DDL asks about the draft.
	u.editCell("Anne")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)
	u.typeRunes("e")
	u.key(tcell.KeyCtrlU)
	u.typeRunes("people")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.applyPreview(t)
	if w.dialog == nil || w.dialog.form == nil || w.dialog.form.GetButtonCount() != 3 {
		t.Fatal("missing guard before DDL")
	}
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.applyPreview(t)
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM people WHERE name='Anne'", "1")
	if w.dialog != nil || w.result != nil {
		t.Fatal(w.dialog, w.result)
	}
}

func TestResultTabSwitchWithRowDraft(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE UNIQUE INDEX names ON users(name)")
	w.app.QueueUpdateDraw(func() {
		w.submit("SELECT 1; SELECT name FROM users ORDER BY name")
		w.focus(resultPanel)
	})
	u.sync(t)
	first := w.results[0].result
	u.editCell("Ann")
	u.sync(t)
	if footer := u.row(23); !strings.Contains(footer, "[ ] 结果") || !strings.Contains(footer, "p预览") || !strings.Contains(footer, "F2 行数") {
		t.Fatal(footer)
	}
	x, y, _, _ := w.table.GetInnerRect()
	u.click(x+1, y-1)
	u.sync(t)
	if w.dialog == nil || w.dialog.form.GetButtonCount() != 3 || w.resultIndex != 1 || len(w.result.edit.Changes) != 1 {
		t.Fatal("switching should prompt before leaving the draft")
	}
	u.key(tcell.KeyEnter) // Return to editing without switching.
	u.typeRunes("p")
	u.applyPreview(t)
	if w.dialog != nil || len(w.results) != 2 || w.resultIndex != 1 || w.results[0].result != first || w.results[1].result != w.result || w.table.GetCell(1, 1).Text != "Ann" {
		t.Fatal(w.dialog, len(w.results), w.resultIndex, w.table.GetCell(1, 1).Text)
	}
	u.editCell("Anne")
	u.typeRunes("]")
	u.key(tcell.KeyLeft) // Wrap to the discard button.
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.dialog != nil || w.result != first || len(w.results[1].result.edit.Changes) != 0 || w.results[1].result.rows != nil || !w.results[1].result.truncated {
		t.Fatal("discarding the draft should close the cursor and continue switching")
	}
	checkScalar(t, sqlConn(w), "SELECT name FROM users ORDER BY name LIMIT 1", "Ann")
}

func TestWorkbenchRowRetry(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE UNIQUE INDEX names ON users(name)")
	u.key(tcell.KeyEnter)
	u.editCell("Grace")
	u.typeRunes("p")
	u.applyPreview(t)
	if w.dialog == nil || !strings.Contains(w.dialog.status.GetText(false), "第 1 行") || w.result.rows != nil {
		t.Fatal(w.dialog)
	}
	u.key(tcell.KeyEsc)
	u.editCell("Else")
	u.typeRunes("p")
	u.applyPreview(t)
	if w.dialog != nil || w.table.GetCell(1, 1).Text != "Else" {
		t.Fatal(w.dialog, w.table.GetCell(1, 1))
	}
}

func TestWorkbenchNullAndEmptyText(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE TABLE items(id INTEGER PRIMARY KEY,v);INSERT INTO items VALUES(1,'old')")
	u.key(tcell.KeyTab)
	u.paste("SELECT * FROM items")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyEnd)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyEnter)
	u.typeRunes("p")
	u.applyPreview(t)
	checkScalar(t, sqlConn(w), "SELECT typeof(v) FROM items", "null")
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyHome)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyEnter)
	u.typeRunes("p")
	u.applyPreview(t)
	checkScalar(t, sqlConn(w), "SELECT typeof(v)||':'||length(v) FROM items", "text:0")
}
