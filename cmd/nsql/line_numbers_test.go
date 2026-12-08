package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func checkEditorLine(t *testing.T, u *terminalTest, row int, gutter, prefix string) {
	t.Helper()
	left, _, _, _ := u.w.input.GetRect()
	x, y, _, _ := u.w.input.GetInnerRect()
	if x-left-1 != len(gutter) {
		t.Fatalf("gutter width = %d, want %d", x-left-1, len(gutter))
	}
	var got strings.Builder
	for col := left + 1; col < x+len(prefix); col++ {
		r, _, _, _ := u.screen.GetContent(col, y+row)
		got.WriteRune(r)
	}
	if want := gutter + prefix; got.String() != want {
		t.Errorf("editor screen row %d starts with %q, want %q", row, got.String(), want)
	}
}

func TestEditorLineNumbers(t *testing.T) {
	u := newTerminalTest(t)
	checkEditorLine(t, u, 0, "1  ", " ")
	u.key(tcell.KeyTab)
	const draft = "SELECT 1;\nSELECT 2;\nSELECT 3;"
	u.paste(draft)
	u.sync(t)
	checkEditorLine(t, u, 0, "1  ", "SELECT 1;")
	checkEditorLine(t, u, 1, "2  ", "SELECT 2;")
	checkEditorLine(t, u, 2, "3  ", "SELECT 3;")
	checkColor := func(row int, want tcell.Color) {
		t.Helper()
		_, style := u.editorCell(row, -3)
		if color, _, _ := style.Decompose(); color != want {
			t.Errorf("line number on row %d has color %v, want %v", row, color, want)
		}
	}
	checkColor(0, tcell.ColorGray)
	checkColor(2, tcell.ColorDefault)
	x, y, _, _ := u.w.input.GetInnerRect()
	u.click(x+4, y+1)
	u.sync(t)
	if _, _, cursor := u.w.input.GetSelection(); cursor != len("SELECT 1;\n")+4 {
		t.Errorf("text click moved cursor to %d", cursor)
	}
	checkColor(1, tcell.ColorDefault)
	checkColor(2, tcell.ColorGray)
	u.click(x-3, y)
	u.sync(t)
	if _, _, cursor := u.w.input.GetSelection(); cursor != 0 {
		t.Errorf("gutter click moved cursor to %d, want 0", cursor)
	}
}

func TestEditorLineNumbersWrapped(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	u.sync(t)
	_, _, width, _ := w.input.GetInnerRect()
	u.paste("SELECT " + strings.Repeat("7", width-3) + ";\nSELECT 2;")
	u.sync(t)
	checkEditorLine(t, u, 0, "1  ", "SELECT ")
	checkEditorLine(t, u, 1, "   ", "777")
	checkEditorLine(t, u, 2, "2  ", "SELECT 2;")
	w.app.QueueUpdateDraw(func() {
		cursor := len("SELECT ") + 1
		w.input.Select(cursor, cursor)
	})
	if _, style := u.editorCell(0, -3); style != tcell.StyleDefault {
		t.Errorf("logical line number is dim with the cursor on its continuation: %v", style)
	}
	x, y, _, _ := w.input.GetInnerRect()
	w.app.QueueEvent(tcell.NewEventMouse(x, y, tcell.WheelDown, tcell.ModNone))
	u.sync(t)
	checkEditorLine(t, u, 0, "   ", "777")
	checkEditorLine(t, u, 1, "2  ", "SELECT 2;")
}

func TestEditorLineNumbersScrolled(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	var draft strings.Builder
	for line := 1; line <= 12; line++ {
		if line > 1 {
			draft.WriteByte('\n')
		}
		fmt.Fprintf(&draft, "SELECT %d;", line)
	}
	w.app.QueueUpdateDraw(func() { w.input.SetText(draft.String(), false) })
	checkEditorLine(t, u, 0, " 1  ", "SELECT 1;")
	x, y, _, _ := w.input.GetInnerRect()
	for range 8 {
		w.app.QueueEvent(tcell.NewEventMouse(x, y, tcell.WheelDown, tcell.ModNone))
	}
	u.sync(t)
	if offset, _ := w.input.GetOffset(); offset != 8 {
		t.Fatalf("editor scrolled to row %d, want 8", offset)
	}
	checkEditorLine(t, u, 0, " 9  ", "SELECT 9;")
	checkEditorLine(t, u, 1, "10  ", "SELECT 10;")
	checkEditorLine(t, u, 3, "12  ", "SELECT 12;")
}

func checkEditorMark(t *testing.T, u *terminalTest, row int, want rune, color tcell.Color) {
	t.Helper()
	got, style := u.editorCell(row, -2)
	fg, _, _ := style.Decompose()
	if got != want || fg != color {
		t.Errorf("editor marker on row %d = %q (%v), want %q (%v)", row, got, fg, want, color)
	}
}

func TestEditorExecutionMarks(t *testing.T) {
	u := newTerminalTest(t)
	u.key(tcell.KeyTab)
	u.paste("-- leading comment\n  SELECT 1;")
	u.key(tcell.KeyF5)
	u.sync(t)
	checkEditorMark(t, u, 0, ' ', tcell.ColorDefault)
	checkEditorMark(t, u, 1, '✓', tcell.ColorGreen)
	if r, _ := u.editorCell(1, -1); r != ' ' {
		t.Errorf("marker overwrote the spacer: %q", r)
	}

	u.key(tcell.KeyCtrlL)
	u.paste("SELECT no_such_column;")
	u.key(tcell.KeyF5)
	u.sync(t)
	checkEditorMark(t, u, 0, '✗', tcell.ColorRed)
}

func TestEditorExecutionMarksFollowStatements(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const draft = "SELECT 1;\nSELECT 2;"
	w.app.QueueUpdateDraw(func() {
		w.input.SetText(draft, false)
		w.input.Select(0, len(draft))
	})
	u.key(tcell.KeyF5)
	u.sync(t)
	checkEditorMark(t, u, 0, '✓', tcell.ColorGreen)
	checkEditorMark(t, u, 1, '✓', tcell.ColorGreen)

	w.app.QueueUpdateDraw(func() { w.input.SetText("SELECT 9;\n\nSELECT 2;", false) })
	checkEditorMark(t, u, 0, ' ', tcell.ColorDefault)
	checkEditorMark(t, u, 1, ' ', tcell.ColorDefault)
	checkEditorMark(t, u, 2, '✓', tcell.ColorGreen)

	u.key(tcell.KeyF5)
	u.sync(t)
	if !w.picking {
		t.Fatal("expected statement selection")
	}
	checkEditorMark(t, u, 2, '✓', tcell.ColorGreen)
	u.key(tcell.KeyF2)
	u.sync(t)
	checkEditorMark(t, u, 2, ' ', tcell.ColorDefault)
	u.key(tcell.KeyEsc)
	u.sync(t)
	checkEditorMark(t, u, 2, '✓', tcell.ColorGreen)
}
