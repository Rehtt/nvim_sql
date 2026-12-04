package main

import (
	"sort"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type numberedRow struct {
	line, row int
}

// lineNumberCache keeps logical line starts and their visible screen rows.
type lineNumberCache struct {
	text                  string
	starts                []int
	digits                int
	width, height, offset int
	rows                  []numberedRow
	statements            []stmtRange
}

func (w *workbench) lineNumberWidth(width int) int {
	c := &w.lineNumbers
	text := w.input.GetText()
	if c.starts == nil || c.text != text {
		c.text = text
		c.starts = append(c.starts[:0], 0)
		for i := 0; i < len(text); i++ {
			if text[i] == '\n' {
				c.starts = append(c.starts, i+1)
			}
		}
		c.digits = len(strconv.Itoa(len(c.starts)))
		c.width = 0 // Invalidate the screen rows after an edit.
		c.statements = nil
	}
	// Leave two columns after the right-aligned number: a marker column
	// and a space before the text.
	gutter := c.digits + 2
	if width <= gutter {
		return 0
	}
	return gutter
}

func (w *workbench) drawLineNumbers(screen tcell.Screen) {
	if w.dialog != nil {
		return
	}
	left, _, _, _ := w.input.GetRect()
	x, y, width, height := w.input.GetInnerRect()
	if x <= left+1 || width <= 0 || height <= 0 {
		return
	}
	c := &w.lineNumbers
	offset, _ := w.input.GetOffset()
	if c.width != width || c.height != height || c.offset != offset {
		c.rows = w.probeLineNumbers(height, offset)
		c.width, c.height, c.offset = width, height, offset
	}
	_, _, cursor := w.input.GetSelection()
	if w.vim.mode == vimVisual || w.vim.mode == vimVisualLine {
		cursor = w.vim.cur
	}
	current := sort.SearchInts(c.starts, cursor+1)
	var marks map[int]bool
	if len(w.executedStatements) > 0 {
		if c.statements == nil {
			c.statements = splitStatements(dialectOf(w.conn), c.text)
		}
		marks = make(map[int]bool)
		for _, s := range c.statements {
			if ok, ran := w.executedStatements[strings.TrimSpace(c.text[s.start:s.end])]; ran {
				line := sort.SearchInts(c.starts, s.start+1)
				marks[line] = ok // The last marked statement wins on a shared line.
			}
		}
	}
	for _, row := range c.rows {
		color := tcell.ColorGray
		if row.line == current {
			color = tcell.ColorDefault
		}
		tview.Print(screen, strconv.Itoa(row.line), left+1, y+row.row, c.digits, tview.AlignRight, color)
		if ok, ran := marks[row.line]; ran {
			// Both runes are single-width even with East Asian widths enabled.
			mark, color := '✗', tcell.ColorRed
			if ok {
				mark, color = '✓', tcell.ColorGreen
			}
			screen.SetContent(x-2, y+row.row, mark, nil, tcell.StyleDefault.Foreground(color))
		}
	}
}

func (w *workbench) probeLineNumbers(height, offset int) []numberedRow {
	c := &w.lineNumbers
	if c.text == "" {
		return append(c.rows[:0], numberedRow{line: 1, row: 0})
	}
	_, start, end := w.input.GetSelection()
	// Select reports the cursor moving; the completion menu must stay open.
	w.input.SetMovedFunc(nil)
	defer w.input.SetMovedFunc(w.closeCompletion)
	defer w.input.Select(start, end)
	rowAt := func(line int) int {
		w.input.Select(c.starts[line], c.starts[line])
		row, _, _, _ := w.input.GetCursor()
		return row
	}
	first := 0
	if offset > 0 {
		// Each logical line takes at least one screen row.
		first = sort.Search(min(len(c.starts), offset+1), func(line int) bool { return rowAt(line) >= offset })
	}
	rows := c.rows[:0]
	for line := first; line < len(c.starts); line++ {
		row := rowAt(line) - offset
		if row >= height {
			break
		}
		rows = append(rows, numberedRow{line: line + 1, row: row})
	}
	return rows
}
