package main

import (
	"testing"

	"github.com/gdamore/tcell/v2"
)

func TestClearWideBefore(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(10, 3)
	screen.SetContent(2, 1, '中', nil, tcell.StyleDefault)
	screen.SetContent(2, 0, 'a', nil, tcell.StyleDefault)
	clearWideBefore(screen, 3, 0, 3)
	if r, _, _, _ := screen.GetContent(2, 1); r != ' ' {
		t.Fatalf("wide character left in place: %q", r)
	}
	if r, _, _, _ := screen.GetContent(2, 0); r != 'a' {
		t.Fatalf("narrow character changed: %q", r)
	}
}
