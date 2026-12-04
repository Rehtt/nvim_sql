package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func TestSplitStatements(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"SELECT 1", []string{"SELECT 1"}},
		{"SELECT 'a;b'; -- c;\nSELECT 2;", []string{"SELECT 'a;b';", "SELECT 2;"}},
		{";; /* x; */  ", nil},
		{"CREATE TEMP TRIGGER t AFTER INSERT ON u BEGIN SELECT CASE WHEN 1 THEN 2 END; DELETE FROM u; END; SELECT 3",
			[]string{"CREATE TEMP TRIGGER t AFTER INSERT ON u BEGIN SELECT CASE WHEN 1 THEN 2 END; DELETE FROM u; END;", "SELECT 3"}},
		{"BEGIN; SELECT 1; END", []string{"BEGIN;", "SELECT 1;", "END"}},
	}
	for _, c := range cases {
		var got []string
		for _, s := range splitStatements(sqliteDialect{}, c.sql) {
			got = append(got, c.sql[s.start:s.end])
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q, want %q", c.sql, got, c.want)
		}
	}
}

func TestPickedStatement(t *testing.T) {
	const draft = "  SELECT 1;\n\n  SELECT 2;"
	list := splitStatements(sqliteDialect{}, draft)
	for _, tc := range []struct{ cursor, want int }{
		{0, 0},
		{list[0].start, 0},
		{list[0].end, 0},
		{list[1].start - 1, 0},
		{list[1].start, 1},
		{len(draft), 1},
	} {
		if got := pickedStatement(list, tc.cursor); got != tc.want {
			t.Errorf("statement at %d = %d, want %d", tc.cursor, got, tc.want)
		}
	}
}

func TestStatementMenuRunsCurrent(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const first = "SELECT 1 AS one;"
	const second = "SELECT \t 2\n  AS two;"
	w.app.QueueUpdateDraw(func() {
		w.input.SetText(first+"\n"+second, false)
		w.input.Select(len(first)+1, len(first)+1)
	})
	u.key(tcell.KeyF5)
	u.sync(t)
	x, y, _, _ := w.input.GetInnerRect() // The cursor starts on the second row.
	for i, want := range []string{"语句", "SELECT 2 AS two;", "全部语句"} {
		if row := u.row(y + 2 + i); !strings.Contains(row, want) {
			t.Errorf("menu row %d = %q, want %q", i, row, want)
		}
	}
	if r, _, _, _ := u.screen.GetContent(x+7, y+2); r != '语' {
		t.Errorf("menu title is not centered: %q", u.row(y+2))
	}
	_, _, style, _ := u.screen.GetContent(x+1, y+3)
	if fg, bg, _ := style.Decompose(); fg != tcell.ColorBlack || bg != focusColor {
		t.Errorf("default option colors = %v / %v", fg, bg)
	}
	if len(w.history) != 0 {
		t.Fatal("opening the menu executed SQL", w.history)
	}
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.picking || !w.input.HasFocus() || len(w.history) != 1 || w.history[0].query != second || w.table.GetCell(0, 1).Text != "two" {
		t.Fatal("Enter did not run just the second statement", w.history)
	}
	checkEditorMark(t, u, 0, ' ', tcell.ColorDefault)
	checkEditorMark(t, u, 1, '✓', tcell.ColorGreen)
	_, style = u.editorCell(1, 0)
	if _, bg, _ := style.Decompose(); bg == statementBackground {
		t.Fatal("statement stayed highlighted after execution")
	}
}

func TestStatementMenuRunsAll(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const first = "INSERT INTO users VALUES ('first');"
	const second = "SELECT 2 AS two;"
	const draft = first + "\n" + second
	w.app.QueueUpdateDraw(func() { w.input.SetText(draft, true) })
	u.key(tcell.KeyF5)
	u.sync(t)
	checkHighlight := func(first, second tcell.Color) {
		t.Helper()
		for row, want := range []tcell.Color{first, second} {
			_, style := u.editorCell(row, 0)
			if fg, bg, _ := style.Decompose(); fg != colorKeyword || bg != want {
				t.Errorf("row %d colors = %v / %v, want %v / %v", row, fg, bg, colorKeyword, want)
			}
		}
		_, _, cursor := w.input.GetSelection()
		if cursor != len(draft) {
			t.Errorf("menu navigation moved editor cursor to %d", cursor)
		}
	}
	checkHighlight(tcell.ColorDefault, statementBackground)
	u.typeRunes("j")
	u.sync(t)
	checkHighlight(statementBackground, statementBackground)
	u.typeRunes("k")
	u.sync(t)
	checkHighlight(tcell.ColorDefault, statementBackground)
	u.key(tcell.KeyDown)
	u.sync(t)
	checkHighlight(statementBackground, statementBackground)
	u.key(tcell.KeyUp)
	u.sync(t)
	checkHighlight(tcell.ColorDefault, statementBackground)
	u.key(tcell.KeyDown)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.picking || len(w.history) != 2 || w.history[0].query != first || w.history[1].query != second {
		t.Fatal("Enter did not run both statements in order", w.history)
	}
	checkEditorMark(t, u, 0, '✓', tcell.ColorGreen)
	checkEditorMark(t, u, 1, '✓', tcell.ColorGreen)
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM users WHERE name='first'", "1")
}

func TestStatementMenuDismissal(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const draft = "SELECT 1;\nSELECT 2;"
	w.app.QueueUpdateDraw(func() { w.input.SetText(draft, true) })
	u.key(tcell.KeyF5)
	u.key(tcell.KeyEsc)
	u.sync(t)
	if w.picking || len(w.history) != 0 || !w.input.HasFocus() {
		t.Fatal("Esc did not close the menu in the editor", w.history)
	}

	u.key(tcell.KeyF5)
	u.key(tcell.KeyLeft)
	u.sync(t)
	if w.picking || len(w.history) != 0 {
		t.Fatal("cursor movement did not dismiss the menu", w.history)
	}

	u.typeRunes("A")
	u.key(tcell.KeyF5)
	u.typeRunes("j")
	u.sync(t)
	if w.picking || len(w.history) != 0 || w.input.GetText() != draft+"j" {
		t.Fatal("typing in insert mode did not dismiss the menu and edit the draft", w.history, w.input.GetText())
	}

	w.app.QueueUpdateDraw(func() { w.input.SetText("SELECT 3 AS answer;", true) })
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.picking || len(w.history) != 1 || w.table.GetCell(0, 1).Text != "answer" {
		t.Fatal("single statement did not run directly", w.history)
	}
}

func TestStatementMenuMouse(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const draft = "SELECT 1;\nSELECT 2;"
	w.app.QueueUpdateDraw(func() { w.input.SetText(draft, true) })
	u.click(74, 1) // Execute button opens the menu.
	u.sync(t)
	x, y, _, _ := w.input.GetInnerRect()
	if !w.picking || !strings.Contains(u.row(y+2), "语句") {
		t.Fatal("Execute button did not open the menu")
	}
	u.click(x, y)
	u.click(x, y)
	u.sync(t)
	if w.picking || len(w.history) != 0 {
		t.Fatal("clicking the editor did not dismiss the menu", w.history)
	}
	w.app.QueueUpdateDraw(func() { w.input.Select(len(draft), len(draft)) })
	u.key(tcell.KeyF5)
	u.click(x+len("SELECT 2;")+1, y+4) // Click the second option while the first is selected.
	u.sync(t)
	if w.picking || len(w.history) != 2 || !w.input.HasFocus() {
		t.Fatal("clicking the menu did not execute all statements", w.history)
	}
}

func TestStatementMenuTruncatesPreview(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const first = "SELECT 1;\n"
	second := "SELECT '" + strings.Repeat("长", 50) + "' AS answer;"
	w.app.QueueUpdateDraw(func() {
		w.input.SetText(first+second, false)
		w.input.Select(len(first), len(first))
	})
	u.key(tcell.KeyF5)
	u.sync(t)
	_, y, _, _ := w.input.GetInnerRect()
	if preview := strings.TrimSpace(u.row(y + 3)); !strings.Contains(preview, "SELECT '长") || !strings.HasSuffix(preview, "…") {
		t.Fatalf("long statement preview = %q", preview)
	}
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.picking || len(w.history) != 1 || w.history[0].query != second {
		t.Fatal("F5 did not execute the full SQL shown in the truncated preview", w.history)
	}
}
