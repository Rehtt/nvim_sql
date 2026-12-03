package main

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func TestResultVisualSelection(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	u.paste("SELECT name, rowid AS id, upper(name) FROM users ORDER BY rowid")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyF2)
	u.key(tcell.KeyCtrlU)
	u.paste("2")
	u.key(tcell.KeyEnter)
	assertCopy := func(keys, want string) {
		t.Helper()
		u.typeRunes(keys)
		u.sync(t)
		if got := string(u.screen.GetClipboardData()); got != want || w.selection != nil || !strings.Contains(u.row(23), "终端") {
			t.Fatalf("after %q: clipboard %q, footer %s", keys, got, u.row(23))
		}
	}
	assertCopy("vy", "Ada")
	assertCopy("yy", "Ada\t1\tADA\n")
	u.typeRunes("G")
	u.sync(t)
	if row, col := w.table.GetSelection(); w.start != 0 || row != 2 || col != 1 {
		t.Fatal("G should stop on second row of first page", w.start, row, col)
	}
	assertCopy("Vjy", "Grace\t2\tGRACE\nLin\t3\tLIN\n")
	u.typeRunes("l")
	u.key(tcell.KeyUp)
	u.sync(t)
	if row, col := w.table.GetSelection(); w.start != 0 || row != 2 || col != 2 {
		t.Fatal("up across page boundary", w.start, row, col)
	}
	assertCopy("gg0vljy", "Ada\t1\nGrace\t2")
	u.typeRunes("vkh")
	u.sync(t)
	x, y, _ := w.table.GetCell(2, 2).GetLastPosition()
	_, _, style, _ := u.screen.GetContent(x, y)
	_, bg, _ := style.Decompose()
	if bg != focusColor || !strings.Contains(u.row(23), "2 行 × 2 列") {
		t.Fatal("missing reverse selection highlight or dimensions", style, u.row(23))
	}
	assertCopy("y", "Ada\t1\nGrace\t2")
	u.typeRunes("$v")
	u.key(tcell.KeyPgDn)
	u.sync(t)
	if !strings.Contains(u.row(23), "3 行 × 1 列") {
		t.Fatal(u.row(23))
	}
	assertCopy("y", "ADA\nGRACE\nLIN")
	u.typeRunes("V")
	u.key(tcell.KeyPgUp)
	assertCopy("y", "Ada\t1\tADA\nGrace\t2\tGRACE\nLin\t3\tLIN\n")
	u.typeRunes("v")
	u.key(tcell.KeyEsc)
	u.typeRunes("y") // A single normal-mode y must wait for its second key.
	u.sync(t)
	if w.selection != nil || !strings.HasPrefix(string(u.screen.GetClipboardData()), "Ada\t1") {
		t.Fatal("Esc did not cancel")
	}
	u.typeRunes("v")
	u.key(tcell.KeyF2)
	u.key(tcell.KeyEsc)
	u.sync(t)
	if w.selection != nil {
		t.Fatal("settings retained the selection")
	}
	u.typeRunes("V")
	u.key(tcell.KeyBacktab)
	u.sync(t)
	if w.selection != nil {
		t.Fatal("panel change retained the selection")
	}
	u.key(tcell.KeyCtrlL)
	u.paste("SELECT name FROM users WHERE 0")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	u.typeRunes("vyVjyyy")
	u.sync(t)
	if w.selection != nil || len(w.pageRows) != 0 || !strings.HasPrefix(string(u.screen.GetClipboardData()), "Ada\t1") {
		t.Fatal("empty result should leave clipboard alone")
	}
}

func TestResultCopyValuesAndDrafts(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE TABLE cells(id INTEGER PRIMARY KEY, t TEXT, b BLOB, e TEXT DEFAULT 'default', g AS (length(e)))")
	const raw = "中\n\t\"[red]\""
	execRowsSQL(t, sqlConn(w), "INSERT INTO cells VALUES(1, '中'||char(10,9)||'\"[red]\"', x'00ff', ''), (2, NULL, x'', 'b')")
	w.app.QueueUpdateDraw(func() {
		w.refresh(true)
		w.previewNode(w.tree.GetCurrentNode()) // cells sorts before users.
	})
	u.typeRunes("lvy")
	u.sync(t)
	if got := string(u.screen.GetClipboardData()); got != raw {
		t.Fatalf("raw single cell = %q", got)
	}
	u.typeRunes("yy")
	u.sync(t)
	if got := string(u.screen.GetClipboardData()); got != "1\t\"中\n\t\"\"[red]\"\"\"\tX'00FF'\t\t0\n" {
		t.Fatalf("TSV row = %q", got)
	}
	u.typeRunes("llv")
	u.editCell("草稿")
	u.key(tcell.KeyDelete)
	u.sync(t)
	if w.selection != nil {
		t.Fatal("edit dialog retained selection")
	}
	u.typeRunes("n")
	u.key(tcell.KeyDown)
	u.editCell("新增")
	u.key(tcell.KeyF5)
	u.typeRunes("ggVjjy")
	u.sync(t)
	if got := string(u.screen.GetClipboardData()); got != "1\t\"中\n\t\"\"[red]\"\"\"\tX'00FF'\t草稿\t0\n\t新增\t\t\t\n2\tNULL\tX''\tb\t1\n" {
		t.Fatalf("drafts across pages = %q", got)
	}
}

func TestYankReturningReusesCursor(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	u.key(tcell.KeyTab)
	u.paste("INSERT INTO users VALUES (''), ('中'||char(9)||'文'), ('last') RETURNING name")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	u.typeRunes("vy")
	u.sync(t)
	if data := u.screen.GetClipboardData(); data == nil || len(data) != 0 {
		t.Fatalf("empty cell = %q", data)
	}
	u.typeRunes("Vjjy")
	u.sync(t)
	if got := string(u.screen.GetClipboardData()); got != "\n\"中\t文\"\nlast\n" {
		t.Fatalf("RETURNING across three pages = %q", got)
	}
	checkScalar(t, sqlConn(u.w), "SELECT count(*) FROM users", "6")
}
