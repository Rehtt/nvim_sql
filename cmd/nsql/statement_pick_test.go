package main

import (
	"reflect"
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

func TestPickStatement(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	u.paste("SELECT 1 AS one;\nSELECT 2 AS two;")
	u.typeRunes("gg")
	u.key(tcell.KeyF5)
	u.sync(t)
	x, y, _, _ := w.input.GetInnerRect()
	style := func(col, row int) tcell.Style {
		_, _, s, _ := u.screen.GetContent(x+col, y+row)
		return s
	}
	if !w.picking || style(0, 0) != focusedControl || style(0, 1) == focusedControl || style(16, 0) == focusedControl {
		t.Fatal("first statement not highlighted:", u.row(23))
	}
	if fg, _, _ := style(0, 1).Decompose(); fg != stmtColors[1] {
		t.Fatal("second statement color:", fg)
	}
	u.typeRunes("j")
	u.sync(t)
	if !w.picking || style(0, 1) != focusedControl || style(0, 0) == focusedControl {
		t.Fatal("j did not move the highlight")
	}
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.picking || w.table.GetCell(0, 0).Text != "two" || !w.input.HasFocus() {
		t.Fatal("Enter ran:", w.table.GetCell(0, 0).Text)
	}
	if style(0, 1) == focusedControl {
		t.Fatal("highlight kept after running")
	}
	// Editing ends picking; a single statement runs directly.
	u.key(tcell.KeyF5)
	u.typeRunes("dd")
	u.sync(t)
	if w.picking {
		t.Fatal("edit kept picking")
	}
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.picking || w.table.GetCell(0, 0).Text != "one" {
		t.Fatal("single statement:", w.table.GetCell(0, 0).Text)
	}
}
