package main

import (
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// historyEntry is one executed statement batch. History lives only for the
// current session.
type historyEntry struct {
	query  string
	at     time.Time
	took   time.Duration
	failed bool
}

func (w *workbench) record(query string, start time.Time, err error) {
	w.addHistory(newHistoryEntry(query, start, err))
}
func newHistoryEntry(query string, start time.Time, err error) historyEntry {
	return historyEntry{query: query, at: start, took: time.Since(start), failed: err != nil}
}
func (w *workbench) addHistory(entries ...historyEntry) {
	previous := len(w.history)
	for _, entry := range entries {
		if entry.query != "" {
			w.history = append(w.history, entry)
		}
	}
	if len(w.history) != previous {
		w.drawHistory()
	}
}

func (w *workbench) drawHistory() {
	t := w.historyTable.Clear()
	if len(w.history) == 0 {
		t.SetSelectable(false, false)
		t.SetCell(0, 0, tview.NewTableCell("暂无执行记录").SetSelectable(false))
		return
	}
	for i, title := range []string{"时间", "耗时", "语句"} {
		t.SetCell(0, i, tview.NewTableCell(title).SetAttributes(tcell.AttrBold).SetSelectable(false))
	}
	// Newest first.
	for i := range w.history {
		e := w.history[len(w.history)-1-i]
		color := tview.Styles.PrimaryTextColor
		if e.failed {
			color = tcell.ColorRed
		}
		took := "<1ms"
		if e.took >= time.Millisecond {
			took = e.took.Round(time.Millisecond).String()
		}
		// One line per entry; keep quotes readable instead of displayText's escapes.
		query := strings.Map(func(r rune) rune {
			if unicode.IsGraphic(r) {
				return r
			}
			return '\uFFFD'
		}, strings.Join(strings.Fields(e.query), " "))
		for j, text := range []string{e.at.Format("15:04:05"), took, query} {
			if j == 2 && !e.failed {
				text = coloredSQL(dialectOf(w.conn), text)
			} else {
				text = tview.Escape(text)
			}
			t.SetCell(i+1, j, tview.NewTableCell(text).SetTextColor(color))
		}
	}
	t.SetSelectable(true, false).SetOffset(0, 0).Select(1, 0)
}

// fillFromHistory replaces the SQL draft with the selected statement without
// running it; u in the editor restores the previous draft.
func (w *workbench) fillFromHistory() {
	row, _ := w.historyTable.GetSelection()
	if row < 1 || row > len(w.history) {
		return
	}
	query := w.history[len(w.history)-row].query
	w.input.Replace(0, len(w.input.GetText()), query)
	w.focus(sqlPanel)
}
