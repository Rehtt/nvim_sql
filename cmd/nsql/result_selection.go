package main

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
)

// row is one-based within the page, matching the table below its fixed header.
// col is a zero-based query field index. Draft inserts follow the cached rows.
type resultPosition struct {
	page, row, col int
}

type resultSelection struct {
	anchor resultPosition
	lines  bool
	pages  map[int][][]string // 选区跨过的预览页，保留离页时看到的值。
}

type resultRange struct {
	first, last resultPosition
	left, right int
}

func (w *workbench) cursor() (resultPosition, bool) {
	row, col := w.table.GetSelection()
	col -= firstDataColumn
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
		last = min(count, r.last.row)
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
		rows := 0
		for page := r.first.page; ; page += w.cfg.PageSize {
			count := len(w.pageRows)
			if page != w.start {
				if w.result.previewSQL != "" {
					count = len(w.selection.pages[page])
				} else {
					count = len(w.result.pageRowIDs(page, w.cfg.PageSize))
				}
			}
			begin, end := r.rowsOnPage(page, count)
			rows += max(0, end-begin+1)
			if page == r.last.page {
				break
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
			w.table.GetCell(i+1, firstDataColumn+j).SetStyle(style).SetTransparency(style == tcell.StyleDefault)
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
		values := w.selection.pages[page]
		ids := w.pageRows
		if page == w.start {
			values = nil
		} else if values == nil {
			ids = w.result.pageRowIDs(page, w.cfg.PageSize)
		}
		count := len(ids)
		if values != nil {
			count = len(values)
		}
		first, last := r.rowsOnPage(page, count)
		for i := first; i <= last; i++ {
			if page != r.first.page || i != first {
				buf.WriteByte('\n')
			}
			for j := r.left; j <= r.right; j++ {
				if j != r.left {
					buf.WriteByte('\t')
				}
				var value string
				if values != nil {
					value = values[i-1][j]
				} else {
					value = w.result.cellValue(ids[i-1], j)
				}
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
	size := w.cfg.PageSize
	r := w.result
	start := w.start
	if direction > 0 {
		count := len(r.data) - r.localStart(start)
		if count < size || (r.previewSQL == "" && count == size) {
			return false
		}
		start += size
	} else {
		if start == 0 {
			return false
		}
		start = max(0, start-size)
	}
	if r.previewSQL != "" {
		page, err := w.readPreviewPage(r.previewSQL, start, size)
		if err != nil {
			w.footer.SetText("读取失败：" + displayText(err.Error()))
			return false
		}
		if len(page.data) == 0 {
			return false
		}
		if sel := w.selection; sel != nil {
			if sel.pages == nil {
				sel.pages = make(map[int][][]string)
			}
			snapshot := make([][]string, len(w.pageRows))
			for i, id := range w.pageRows {
				snapshot[i] = make([]string, len(r.columns))
				for j := range r.columns {
					snapshot[i][j] = r.cellValue(id, j)
				}
			}
			sel.pages[w.start] = snapshot
			delete(sel.pages, start)
		}
		w.setPreviewPage(page, start)
	} else {
		w.start = start
	}
	w.drawPage()
	return len(w.pageRows) > 0
}

func (w *workbench) resultKey(e *tcell.EventKey) bool {
	prev := w.pendingKey
	w.pendingKey = 0
	if e.Rune() == 'e' && len(w.result.columns) > 0 {
		w.exportForm()
		return true
	}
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
			w.table.Select(1, firstDataColumn+col)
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
	w.table.Select(row, firstDataColumn+col)
	return true
}
