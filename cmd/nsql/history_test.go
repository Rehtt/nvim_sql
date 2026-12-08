package main

import (
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

func TestHistoryScroll(t *testing.T) {
	old := historyScrollInterval
	historyScrollInterval = 20 * time.Millisecond
	t.Cleanup(func() { historyScrollInterval = old })
	u := newTerminalTest(t)
	w := u.w
	const older = "SELECT 'an older long statement'"
	const query = "SELECT\n  'this long statement scrolls across the history panel'"
	const tail = "SELECT 'this long statement scrolls across the history panel'"
	want := coloredSQL(sqliteDialect{}, tail)
	wantOlder := coloredSQL(sqliteDialect{}, older)
	u.key(tcell.KeyTab)
	for _, sql := range []string{older, "END", query} {
		w.app.QueueUpdateDraw(func() { w.input.SetText(sql, false) })
		u.key(tcell.KeyF5)
		u.sync(t)
	}
	// Distinguish the draft from the history entry before testing Enter.
	w.app.QueueUpdateDraw(func() { w.input.SetText("", false) })
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)

	type historyState struct {
		row, offset int
		manual      bool
		first       string
		second      string
		third       string
		focus       bool
	}
	read := func() (state historyState) {
		w.app.QueueUpdate(func() {
			state.row, _ = w.historyTable.GetSelection()
			state.offset, state.manual = w.historyOffset, w.historyManual
			state.first = w.historyTable.GetCell(1, 2).Text
			state.second = w.historyTable.GetCell(2, 2).Text
			state.third = w.historyTable.GetCell(3, 2).Text
			state.focus = w.historyTable.HasFocus()
		})
		return state
	}
	u.sync(t)
	for deadline := time.Now().Add(3 * time.Second); ; {
		state := read()
		if state.offset > 0 {
			if !state.focus || state.row != 1 || state.manual || state.first == want || state.third != wantOlder {
				t.Fatalf("unexpected automatic scroll: %+v", state)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("selected row did not scroll: %+v", state)
		}
		time.Sleep(historyScrollInterval)
	}

	// Go left to offset zero in manual mode, starting from wherever the timer left off.
	for {
		u.typeRunes("h")
		u.sync(t)
		if state := read(); !state.manual {
			t.Fatalf("manual scroll did not start: %+v", state)
		} else if state.offset == 0 {
			break
		}
	}
	u.typeRunes("ll")
	u.sync(t)
	if state := read(); !state.manual || state.offset != 2 {
		t.Fatalf("two right steps: %+v", state)
	}
	time.Sleep(3 * historyScrollInterval)
	u.sync(t)
	if state := read(); state.offset != 2 {
		t.Fatalf("timer moved a manually scrolled row: %+v", state)
	}
	u.typeRunes("h")
	u.sync(t)
	if state := read(); state.offset != 1 {
		t.Fatalf("one left step: %+v", state)
	}
	u.typeRunes("j")
	u.sync(t)
	time.Sleep(3 * historyScrollInterval)
	if state := read(); state.row != 2 || state.offset != 0 || state.manual || state.first != want || state.second != "END" {
		t.Fatalf("short row or previously selected row scrolled: %+v", state)
	}

	u.key(tcell.KeyUp)
	u.key(tcell.KeyRight)
	u.sync(t)
	if state := read(); state.row != 1 || !state.manual || state.offset == 0 {
		t.Fatalf("arrow keys did not scroll the selected row: %+v", state)
	}
	u.click(2, 18) // Second history row on the 80×24 test screen.
	u.sync(t)
	if state := read(); state.row != 2 || state.offset != 0 || state.manual || state.first != want {
		t.Fatalf("mouse selection did not reset scroll: %+v", state)
	}
	u.key(tcell.KeyUp)
	u.key(tcell.KeyRight)
	u.key(tcell.KeyTab)
	u.sync(t)
	if state := read(); state.focus || state.offset != 0 || state.manual || state.first != want {
		t.Fatalf("focus change did not reset scroll: %+v", state)
	}
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if !w.input.HasFocus() || w.input.GetText() != query {
		t.Fatalf("Enter filled %q, want %q", w.input.GetText(), query)
	}
}

func TestHistoryScrollCycle(t *testing.T) {
	old := historyScrollInterval
	historyScrollInterval = 20 * time.Millisecond
	t.Cleanup(func() { historyScrollInterval = old })
	u := newTerminalTest(t)
	w := u.w
	const sql = "SELECT '中文'"
	w.app.QueueUpdateDraw(func() {
		w.addHistory(historyEntry{query: sql})
	})
	u.key(tcell.KeyBacktab)
	u.sync(t)

	awaitOffset := func(wantOffset int, paused bool, wantText string) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); ; {
			var offset, pause int
			var cell string
			w.app.QueueUpdate(func() {
				offset, pause = w.historyOffset, w.historyPause
				cell = w.historyTable.GetCell(1, 2).Text
			})
			if offset == wantOffset && (pause > 0) == paused {
				if cell != wantText {
					t.Fatalf("offset %d: %q, want %q", offset, cell, wantText)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("offset = %d, pause = %d, want offset %d and paused = %v", offset, pause, wantOffset, paused)
			}
			time.Sleep(historyScrollInterval / 4)
		}
	}
	// The SQL column is four cells wide. At the end, one blank stands in
	// for the visible half of 中, followed by 文 and the closing quote.
	awaitOffset(9, true, " "+coloredSQLFrom(sqliteDialect{}, sql, len("SELECT '中")))
	awaitOffset(0, true, coloredSQL(sqliteDialect{}, sql))
	awaitOffset(1, false, coloredSQLFrom(sqliteDialect{}, sql, 1))
	u.key(tcell.KeyTab)
	u.sync(t)
}
