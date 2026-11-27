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
