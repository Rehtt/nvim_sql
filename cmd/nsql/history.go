package main

import (
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

// Tests shorten the time between history scroll steps.
var historyScrollInterval = 300 * time.Millisecond

const historyPauseTicks = 5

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
	w.resetHistoryScroll(0)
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
		t.SetCell(i+1, 0, tview.NewTableCell(e.at.Format("15:04:05")).SetTextColor(color))
		t.SetCell(i+1, 1, tview.NewTableCell(took).SetTextColor(color))
		t.SetCell(i+1, 2, tview.NewTableCell("").SetTextColor(color))
		w.renderHistoryRow(i + 1)
	}
	t.SetSelectable(true, false).SetOffset(0, 0).Select(1, 0)
	w.startHistoryScroll()
}

func historyLine(e historyEntry) string {
	// One line per entry; keep quotes readable instead of displayText's escapes.
	return strings.Map(func(r rune) rune {
		if unicode.IsGraphic(r) {
			return r
		}
		return '\uFFFD'
	}, strings.Join(strings.Fields(e.query), " "))
}

func (w *workbench) configureHistory() {
	t := w.historyTable
	previous := 0
	t.SetSelectionChangedFunc(func(row, _ int) {
		if row == previous {
			return
		}
		w.resetHistoryScroll(previous)
		previous = row
		w.renderHistoryRow(row)
		w.startHistoryScroll()
	})
	t.SetBlurFunc(func() {
		row, _ := t.GetSelection()
		w.resetHistoryScroll(row)
	})
	t.SetMouseCapture(func(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if !t.InRect(event.Position()) {
			return action, event
		}
		// tview blurs and refocuses the table even when it already has focus.
		if action == tview.MouseLeftDown && t.HasFocus() {
			return tview.MouseConsumed, nil
		}
		if action == tview.MouseLeftClick {
			// Clicking a header or empty space should keep the current row.
			if row, _ := t.CellAt(event.Position()); row < 1 || row > len(w.history) {
				return tview.MouseConsumed, nil
			}
		}
		return action, event
	})
}

func (w *workbench) historySQLWidth() int {
	t := w.historyTable
	_, _, width, height := t.GetInnerRect()
	if height < 2 {
		return 0
	}
	rowOffset, _ := t.GetOffset()
	// The fixed header and the visible data rows determine tview's column widths.
	width -= 2 // One space after each of the first two columns.
	for col := 0; col < 2; col++ {
		columnWidth := tview.TaggedStringWidth(t.GetCell(0, col).Text)
		for row := rowOffset + 1; row < min(rowOffset+height, t.GetRowCount()); row++ {
			columnWidth = max(columnWidth, tview.TaggedStringWidth(t.GetCell(row, col).Text))
		}
		width -= columnWidth
	}
	return max(0, width)
}

func (w *workbench) historyScrollLimit(row int) int {
	if row < 1 || row > len(w.history) {
		return 0
	}
	width := w.historySQLWidth()
	if width == 0 {
		return 0
	}
	return max(0, uniseg.StringWidth(historyLine(w.history[len(w.history)-row]))-width)
}

func (w *workbench) renderHistoryRow(row int) {
	if row < 1 || row > len(w.history) {
		return
	}
	e := w.history[len(w.history)-row]
	line := historyLine(e)
	// Match tview's grapheme widths. If the offset splits a wide grapheme,
	// leave its remaining columns blank.
	start, remaining := 0, w.historyOffset
	graphemes := uniseg.NewGraphemes(line)
	for remaining > 0 && graphemes.Next() {
		remaining -= graphemes.Width()
		_, start = graphemes.Positions()
	}
	text := ""
	if e.failed {
		text = tview.Escape(line[start:])
	} else {
		text = coloredSQLFrom(dialectOf(w.conn), line, start)
	}
	w.historyTable.GetCell(row, 2).SetText(strings.Repeat(" ", max(0, -remaining)) + text)
}

func (w *workbench) stopHistoryTimer() {
	w.historyTick++
	if w.historyTimer != nil {
		w.historyTimer.Stop()
		w.historyTimer = nil
	}
}

func (w *workbench) resetHistoryScroll(row int) {
	w.stopHistoryTimer()
	offset := w.historyOffset
	w.historyOffset, w.historyManual, w.historyPause = 0, false, 0
	if offset > 0 {
		w.renderHistoryRow(row)
	}
}

func (w *workbench) startHistoryScroll() {
	if w.historyTimer != nil || w.stopping || w.screen == nil || !w.historyFocused() || w.historyManual {
		return
	}
	row, _ := w.historyTable.GetSelection()
	if w.historyScrollLimit(row) == 0 {
		return
	}
	id := w.historyTick
	w.historyTimer = time.AfterFunc(historyScrollInterval, func() {
		w.app.QueueUpdateDraw(func() {
			if id != w.historyTick {
				return
			}
			w.historyTimer = nil
			if !w.historyFocused() || w.historyManual {
				return
			}
			row, _ := w.historyTable.GetSelection()
			limit := w.historyScrollLimit(row)
			if limit == 0 {
				return
			}
			if w.historyPause > 0 {
				w.historyPause--
			}
			if w.historyPause == 0 {
				if w.historyOffset >= limit {
					w.historyOffset = 0
				} else {
					w.historyOffset++
				}
				if w.historyOffset == 0 || w.historyOffset == limit {
					w.historyPause = historyPauseTicks
				}
				w.renderHistoryRow(row)
			}
			w.startHistoryScroll()
		})
	})
}

func (w *workbench) historyFocused() bool {
	return w.panel == historyPanel && w.dialog == nil && w.historyTable.HasFocus()
}

func (w *workbench) updateHistoryScroll(screen tcell.Screen) {
	if !w.historyFocused() {
		return
	}
	// The table has laid out its visible rows and columns for the current size.
	if w.historyOffset > 0 {
		row, _ := w.historyTable.GetSelection()
		if limit := w.historyScrollLimit(row); w.historyOffset > limit {
			w.historyOffset = limit
			w.renderHistoryRow(row)
			w.historyTable.Draw(screen)
		}
	}
	w.startHistoryScroll()
}

func (w *workbench) historyKey(e *tcell.EventKey) bool {
	var delta int
	switch {
	case e.Key() == tcell.KeyLeft || e.Rune() == 'h':
		delta = -1
	case e.Key() == tcell.KeyRight || e.Rune() == 'l':
		delta = 1
	default:
		return false
	}
	row, _ := w.historyTable.GetSelection()
	if limit := w.historyScrollLimit(row); limit > 0 {
		w.stopHistoryTimer()
		w.historyManual = true
		w.historyOffset = min(max(0, w.historyOffset+delta), limit)
		w.renderHistoryRow(row)
	}
	return true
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
