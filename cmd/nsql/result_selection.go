package main

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
)

// row is one-based within the page, matching the table below its fixed header.
// Draft inserts follow the cached database rows on their own page.
type resultPosition struct {
	page, row, col int
}

type resultSelection struct {
	anchor resultPosition
	lines  bool
}

type resultRange struct {
	first, last resultPosition
	left, right int
}

func (w *workbench) cursor() (resultPosition, bool) {
	row, col := w.table.GetSelection()
	return resultPosition{w.start, row, col}, w.result != nil && row > 0 && row <= len(w.pageRows) && col >= 0 && col < len(w.result.columns)
}

func (w *workbench) selectedRange(cursor resultPosition) resultRange {
	a := w.selection.anchor
	r := resultRange{a, cursor, min(a.col, cursor.col), max(a.col, cursor.col)}
	if a.page > cursor.page || (a.page == cursor.page && a.row > cursor.row) {
		r.first, r.last = cursor, a
	}
	if w.selection.lines {
		r.left, r.right = 0, len(w.result.columns)-1
	}
	return r
}

func (r resultRange) rowsOnPage(page, count int) (first, last int) {
	if page < r.first.page || page > r.last.page {
		return 1, 0
	}
	first, last = 1, count
	if page == r.first.page {
		first = r.first.row
	}
	if page == r.last.page {
		last = r.last.row
	}
	return
}

func (w *workbench) clearSelection() {
	w.pendingKey = 0
	if w.selection != nil {
		w.selection = nil
		w.paintSelection()
		w.updatePanels()
	}
}

func (w *workbench) paintSelection() {
	var first, last, left, right int
	cursor, ok := w.cursor()
	if w.selection != nil && ok {
		r := w.selectedRange(cursor)
		first, last = r.rowsOnPage(w.start, len(w.pageRows))
		left, right = r.left, r.right
		rows := r.last.page - r.first.page + r.last.row - r.first.row + 1
		if d := w.result.edit; d != nil {
			for _, c := range d.Changes {
				if c.Row < 0 && c.Anchor >= r.first.page && c.Anchor < r.last.page {
					rows++
				}
			}
		}
		w.footer.SetText(fmt.Sprintf("已选 %d 行 × %d 列  y 复制  Esc 取消", rows, right-left+1))
	}
	for i := range w.pageRows {
		for j := range w.result.columns {
			style := tcell.StyleDefault
			if i+1 >= first && i+1 <= last && j >= left && j <= right {
				style = focusedControl
			}
			w.table.GetCell(i+1, j).SetStyle(style).SetTransparency(style == tcell.StyleDefault)
		}
	}
}

func tsvField(s string) string {
	if strings.ContainsAny(s, "\t\r\n\"") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func (w *workbench) yank(cursor resultPosition) {
	r := w.selectedRange(cursor)
	raw := !w.selection.lines && r.first == r.last
	var buf strings.Builder
	for page := r.first.page; ; page += w.cfg.PageSize {
		ids := w.pageRows
		if page != w.start {
			ids = w.result.pageRowIDs(page, w.cfg.PageSize)
		}
		first, last := r.rowsOnPage(page, len(ids))
		for i := first; i <= last; i++ {
			if page != r.first.page || i != first {
				buf.WriteByte('\n')
			}
			for j := r.left; j <= r.right; j++ {
				if j != r.left {
					buf.WriteByte('\t')
				}
				value := w.result.cellValue(ids[i-1], j)
				if !raw {
					value = tsvField(value)
				}
				buf.WriteString(value)
			}
		}
		if page == r.last.page {
			break
		}
	}
	status, err := copyResult(w.screen, buf.String(), w.selection.lines)
	w.clearSelection()
	if err != nil {
		status = "复制失败：" + displayText(err.Error())
	}
	w.flash(status)
}

func (w *workbench) changePage(direction int) bool {
	start := w.start
	if direction > 0 && len(w.result.data)-start > w.cfg.PageSize {
		w.start += w.cfg.PageSize
	} else if direction < 0 {
		w.start = max(0, start-w.cfg.PageSize)
	}
	if start == w.start {
		return false
	}
	w.drawPage()
	return len(w.pageRows) > 0
}

func (w *workbench) resultKey(e *tcell.EventKey) bool {
	prev := w.pendingKey
	w.pendingKey = 0
	cursor, ok := w.cursor()
	if !ok {
		return false
	}
	row, col := cursor.row, cursor.col
	key := e.Rune()
	switch e.Key() {
	case tcell.KeyLeft:
		key = 'h'
	case tcell.KeyRight:
		key = 'l'
	case tcell.KeyUp:
		key = 'k'
	case tcell.KeyDown:
		key = 'j'
	case tcell.KeyPgUp, tcell.KeyPgDn:
		direction := 1
		if e.Key() == tcell.KeyPgUp {
			direction = -1
		}
		if w.changePage(direction) {
			w.table.Select(1, col)
		}
		return true
	case tcell.KeyEsc:
		w.clearSelection()
		return true
	}
	switch key {
	case 'h':
		col = max(0, col-1)
	case 'l':
		col = min(len(w.result.columns)-1, col+1)
	case 'j':
		if row < len(w.pageRows) {
			row++
		} else if w.changePage(1) {
			row = 1
		} else {
			return true
		}
	case 'k':
		if row > 1 {
			row--
		} else if w.changePage(-1) {
			row = len(w.pageRows)
		} else {
			return true
		}
	case '0':
		col = 0
	case '$':
		col = len(w.result.columns) - 1
	case 'g':
		if prev != 'g' {
			w.pendingKey = 'g'
			return true
		}
		row = 1
	case 'G':
		row = len(w.pageRows)
	case 'v', 'V':
		w.selection = &resultSelection{anchor: cursor, lines: key == 'V'}
		w.paintSelection()
		return true
	case 'e':
		w.exportForm()
		return true
	case 'y':
		if w.selection == nil {
			if prev != 'y' {
				w.pendingKey = 'y'
				return true
			}
			w.selection = &resultSelection{anchor: cursor, lines: true}
		}
		w.yank(cursor)
		return true
	default:
		return false
	}
	w.table.Select(row, col)
	return true
}
