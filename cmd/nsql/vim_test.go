package main

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

func TestVimEditor(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	u.sync(t)
	if w.vim.mode != vimNormal || !strings.Contains(u.row(1), "NORMAL") {
		t.Fatal("default mode:", u.row(1))
	}
	cursor := func() int {
		_, _, end := w.input.GetSelection()
		return end
	}
	steps := []struct {
		keys, text string
		pos        int
	}{
		{"q", "", 0}, // Normal-mode letters never reach the text.
		{"iSELECT a, b FROM users", "SELECT a, b FROM users", 22},
		{"\x1b0w", "SELECT a, b FROM users", 7},
		{"dw", "SELECT , b FROM users", 7},
		{"u", "SELECT a, b FROM users", 7},
		{"cwname\x1b", "SELECT name, b FROM users", 10},
		{"$x", "SELECT name, b FROM user", 23},
		{"yyp", "SELECT name, b FROM user\nSELECT name, b FROM user", 25},
		{"kdd", "SELECT name, b FROM user", 0},
		{"Oxx\x1bjA;\x1b", "xx\nSELECT name, b FROM user;", 27},
		{"ggdj", "", 0},
		{"iabc def\x1b0vey", "abc def", 0},
		{"P", "abcabc def", 2},
		{"$bvlld", "abcabc ", 6},
	}
	for _, s := range steps {
		for _, r := range s.keys {
			if r == '\x1b' {
				u.key(tcell.KeyEsc)
			} else {
				u.typeRunes(string(r))
			}
		}
		u.sync(t)
		if got := w.input.GetText(); got != s.text || cursor() != s.pos || !w.input.HasFocus() {
			t.Fatalf("%q: %q at %d, want %q at %d", s.keys, got, cursor(), s.text, s.pos)
		}
		switch s.keys {
		case "yyp":
			if got := string(u.screen.GetClipboardData()); got != "SELECT name, b FROM user\n" {
				t.Fatalf("yy clipboard: %q", got)
			}
		case "iabc def\x1b0vey":
			if got := string(u.screen.GetClipboardData()); got != "abc" || !strings.Contains(u.row(23), "剪贴板") {
				t.Fatalf("visual y clipboard: %q %s", got, u.row(23))
			}
		}
	}

	// A visual selection runs with F5. Esc leaves insert mode first, then
	// returns from normal mode to the tree.
	u.key(tcell.KeyCtrlL)
	u.paste("SELECT 1 AS one;\nSELECT 2 AS two")
	u.typeRunes("ggV")
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.table.GetCell(0, 0).Text != "one" || w.vim.mode != vimVisualLine || !strings.Contains(u.row(1), "V-LINE") {
		t.Fatal("visual F5:", w.table.GetCell(0, 0).Text, u.row(1))
	}
	u.typeRunes("i") // Ignored in visual mode.
	u.key(tcell.KeyEsc)
	u.typeRunes("i")
	u.sync(t)
	if w.vim.mode != vimInsert || !strings.Contains(u.row(23), "Ctrl+Space") {
		t.Fatal("insert:", u.row(23))
	}
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyEsc)
	u.sync(t)
	if !w.tree.HasFocus() {
		t.Fatal("Esc in normal mode should return to the tree")
	}
	u.typeRunes("ii")
	u.key(tcell.KeyTab)
	u.sync(t)
	if w.vim.mode != vimNormal || !strings.HasPrefix(w.input.GetText(), "SELECT 1") {
		t.Fatal("refocus starts in normal mode:", w.vim.mode, w.input.GetText())
	}
}

func TestCopyStatusExpires(t *testing.T) {
	t.Setenv("NVIM", "")
	old := flashDuration
	flashDuration = 50 * time.Millisecond
	t.Cleanup(func() { flashDuration = old })
	u := newTerminalTest(t)
	u.key(tcell.KeyTab)
	u.typeRunes("iSELECT 1")
	u.key(tcell.KeyEsc)
	u.typeRunes("yy")
	u.sync(t)
	if !strings.Contains(u.row(23), "剪贴板") {
		t.Fatal("copy status:", u.row(23))
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(u.row(23), "i/a/o 插入") {
		if time.Now().After(deadline) {
			t.Fatal("copy status did not expire:", u.row(23))
		}
		time.Sleep(10 * time.Millisecond)
		u.sync(t)
	}
}

func TestVimCountsRepeatAndObjects(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	cursor := func() int {
		_, _, end := w.input.GetSelection()
		return end
	}
	steps := []struct {
		keys, text string
		pos        int
	}{
		{"ia b c d e f\x1b0", "a b c d e f", 0},
		{"2dw", "c d e f", 0},
		{"d2w", "e f", 0},
		{"u", "c d e f", 0},
		{"3x", " e f", 0},
		{".", "f", 0},
		{"ccSELECT id, name FROM t\x1b0", "SELECT id, name FROM t", 0},
		{"wcwuid\x1b", "SELECT uid, name FROM t", 9},
		{"2w.", "SELECT uid, uid FROM t", 14},
		{"02l3ix\x1b", "SExxxLECT uid, uid FROM t", 4},
		{"0d$", "", 0},
		{"iWHERE a = 'it''s' AND f(x, (y))\x1b", "WHERE a = 'it''s' AND f(x, (y))", 30},
		{"012lci'ok\x1b", "WHERE a = 'ok' AND f(x, (y))", 12},
		{"$hhdi(", "WHERE a = 'ok' AND f(x, ())", 25},
		{"u$hh2di(", "WHERE a = 'ok' AND f()", 21},
		{"0daw", "a = 'ok' AND f()", 0},
		{"3wyiwP", "a = 'okok' AND f()", 6},
		{"0viwd", " = 'okok' AND f()", 0},
		{"ddiL1\nL2\nL3\nL4\x1bgg", "L1\nL2\nL3\nL4", 0},
		{"2j", "L1\nL2\nL3\nL4", 6},
		{"2gg", "L1\nL2\nL3\nL4", 3},
		{"2dd", "L1\nL4", 3},
		{"Ox\x1b.", "L1\nx\nx\nL4", 3},
		{"G2yyP", "L1\nx\nx\nL4\nL4", 7},
		{"gg2yy3jp", "L1\nx\nx\nL4\nL1\nx\nL4", 10},
		{"gg2oz\x1b", "L1\nz\nz\nx\nx\nL4\nL1\nx\nL4", 5},
	}
	for _, s := range steps {
		for _, r := range s.keys {
			switch r {
			case '\x1b':
				u.key(tcell.KeyEsc)
			case '\n':
				u.key(tcell.KeyEnter)
			default:
				u.typeRunes(string(r))
			}
		}
		u.sync(t)
		if got := w.input.GetText(); got != s.text || cursor() != s.pos {
			t.Fatalf("%q: %q at %d, want %q at %d", s.keys, got, cursor(), s.text, s.pos)
		}
	}
}

func TestTextObject(t *testing.T) {
	cases := []struct {
		text   string
		p      int
		kind   rune
		around bool
		count  int
		want   string
		ok     bool
	}{
		{"foo bar baz", 5, 'w', false, 1, "bar", true},
		{"foo bar baz", 5, 'w', true, 1, "bar ", true},
		{"foo bar", 5, 'w', true, 1, " bar", true},
		{`a "x""y" b`, 4, '"', false, 1, `x""y`, true},
		{`a 'x' b`, 0, '\'', false, 1, "x", true}, // Before the first quote picks the next string.
		{`a 'x' b`, 6, '\'', false, 1, "", false},
		{"f(a, g(b))", 7, '(', false, 1, "b", true},
		{"f(a, g(b))", 7, '(', false, 2, "a, g(b)", true},
		{"f(a, g(b))", 6, ')', true, 1, "(b)", true},
		{"f(a, g(b))", 0, '(', false, 1, "", false},
		{"x\n(\n y\n)", 5, 'b', false, 1, "\n y\n", true},
	}
	for _, c := range cases {
		a, b, ok := textObject(c.text, c.p, c.kind, c.around, c.count)
		if ok != c.ok || ok && c.text[a:b] != c.want {
			t.Errorf("%q at %d %c around=%v: %v %q, want %v %q", c.text, c.p, c.kind, c.around, ok, c.text[a:b], c.ok, c.want)
		}
	}
}
