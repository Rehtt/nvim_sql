package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

func TestHighlightSQL(t *testing.T) {
	const sql = "select count(*) from users where id = :id and n > 1.5 or s = 'x' /* c */ -- d\nlimit 1"
	for _, d := range []sqlDialect{sqliteDialect{}, mysqlDialect{}, pgDialect{}} {
		got := map[string]sqlSpan{}
		for _, s := range highlightSQL(d, sql) {
			got[sql[s.start:s.end]] = s
		}
		for text, want := range map[string]tcell.Color{
			"select": colorKeyword, "from": colorKeyword, "limit": colorKeyword,
			"count": colorFunction, "'x'": colorString, "1.5": colorNumber, "1": colorNumber,
			"/* c */": colorComment, "-- d": colorComment,
		} {
			if s, ok := got[text]; !ok || s.color != want {
				t.Errorf("%T: %q = %v, want %v", d, text, s.color, want)
			}
		}
		if !got["count"].italic {
			t.Errorf("%T: function is not italic", d)
		}
		if _, ok := got["users"]; ok {
			t.Errorf("%T: plain identifier colored", d)
		}
	}
	if got := highlightSQL(sqliteDialect{}, "select '\xff'"); got != nil {
		t.Errorf("invalid UTF-8 colored: %v", got)
	}
	if got := coloredSQL(sqliteDialect{}, "select [x]"); !strings.Contains(got, "[#cf8e6d::]select[-::-]") || !strings.Contains(got, "[x[]") {
		t.Errorf("coloredSQL = %q", got)
	}
}

func TestColoredSQLFrom(t *testing.T) {
	const sql = "SELECT '中文字符'"
	start := len("SELECT '中文")
	want := fmt.Sprintf("[#%06x::]字符'[-::-]", colorString.Hex())
	if got := coloredSQLFrom(sqliteDialect{}, sql, start); got != want {
		t.Fatalf("coloredSQLFrom = %q, want %q", got, want)
	}
}

// cellColor returns the foreground color and style of the editor cell at the
// given screen row and column inside the editor's text area.
func (u *terminalTest) editorCell(row, col int) (rune, tcell.Style) {
	x, y, _, _ := u.w.input.GetInnerRect()
	r, _, style, _ := u.screen.GetContent(x+col, y+row)
	return r, style
}

func TestEditorSyntaxColors(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.click(23, 2)
	u.paste("select 'Ada', 1 -- 中文\nfrom users where name = 'Lin' and n = 12345678901234567890123456789012345678901234567890")
	u.sync(t)
	fg := func(row, col int) tcell.Color {
		_, style := u.editorCell(row, col)
		c, _, _ := style.Decompose()
		return c
	}
	if c := fg(0, 0); c != colorKeyword {
		t.Fatalf("keyword color %v", c)
	}
	if c := fg(0, 7); c != colorString {
		t.Fatalf("string color %v", c)
	}
	if c := fg(0, 16); c != colorComment {
		t.Fatalf("comment color %v", c)
	}
	if c := fg(1, 5); c == colorKeyword || c == colorString {
		t.Fatalf("identifier colored %v", c)
	}
	// The long number wraps; its second row keeps the number color.
	_, _, width, _ := w.input.GetInnerRect()
	if width < 100 {
		var found bool
		for row := 2; row < 5; row++ {
			if r, _ := u.editorCell(row, 0); r >= '0' && r <= '9' {
				found = fg(row, 0) == colorNumber
			}
		}
		if !found {
			t.Fatal("wrapped number lost its color")
		}
	}

	// Visual selection keeps its reverse style and direction.
	u.typeRunes("0v$")
	u.sync(t)
	_, style := u.editorCell(1, 0) // The cursor was on the second line.
	if _, _, attr := style.Decompose(); attr&tcell.AttrReverse == 0 {
		t.Fatal("selection lost reverse style")
	}
	_, before, after := w.input.GetSelection()
	u.sync(t)
	_, start, end := w.input.GetSelection()
	if start != before || end != after {
		t.Fatalf("selection changed: %d-%d to %d-%d", before, after, start, end)
	}

	// The statement highlight preserves syntax colors.
	u.key(tcell.KeyEsc) // Leaves visual mode.
	u.typeRunes("A")
	u.paste(";select 2")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyDown)
	u.sync(t)
	if !w.picking {
		t.Fatal("not picking")
	}
	for col := 0; col < 6; col++ {
		_, style := u.editorCell(0, col)
		if fg, bg, _ := style.Decompose(); fg != colorKeyword || bg != statementBackground {
			t.Fatalf("keyword colors while picking = %v / %v", fg, bg)
		}
	}
}

func TestEditorSyntaxKeepsCompletion(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.click(23, 2)
	u.typeRunes("iselect * from users u where u.")
	u.sync(t)
	if len(w.completion.items) == 0 {
		t.Fatal("completion menu closed by syntax drawing")
	}
}

func TestHistorySyntaxColors(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	w.addHistory(newHistoryEntry("select 1", time.Now(), nil))
	u.sync(t)
	cell := w.historyTable.GetCell(1, 2)
	if !strings.Contains(cell.Text, "[#cf8e6d") {
		t.Fatalf("history cell not colored: %q", cell.Text)
	}
	w.addHistory(newHistoryEntry("select 1", time.Now(), errors.New("boom")))
	if cell := w.historyTable.GetCell(1, 2); strings.Contains(cell.Text, "[#") || cell.Color != tcell.ColorRed {
		t.Fatalf("failed entry: %q %v", cell.Text, cell.Color)
	}
}
