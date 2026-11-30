package main

import (
	"strings"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	ast "github.com/rqlite/sql"
)

// stmtRange is a byte range of one statement in the editor text, from its
// first token through its semicolon. Comments between statements are outside.
type stmtRange struct{ start, end int }

// splitStatements splits sql at top-level semicolons. Semicolons inside a
// CREATE TRIGGER body (BEGIN ... END) or a CREATE FUNCTION/PROCEDURE body
// (BEGIN ATOMIC ... END) belong to the statement. Statements made only of
// comments are dropped.
func splitStatements(d sqlDialect, sql string) []stmtRange {
	if !utf8.ValidString(sql) {
		return []stmtRange{{0, len(sql)}}
	}
	var list []stmtRange
	cur := stmtRange{-1, -1}
	var head []ast.Token // Leading keywords, enough to spot CREATE TRIGGER.
	trigger, depth := false, 0
	var prev ast.Token
	flush := func() {
		if cur.start >= 0 {
			list = append(list, cur)
		}
		cur, head, trigger, depth, prev = stmtRange{-1, -1}, nil, false, 0, ast.ILLEGAL
	}
	d.scan(sql, func(k ast.Token, lit string, start, end int) bool {
		if k == ast.COMMENT {
			return true
		}
		if !trigger && prev == ast.BEGIN && len(head) > 0 && head[0] == ast.CREATE && strings.EqualFold(lit, "ATOMIC") {
			// A SQL-standard function body: BEGIN was already seen, so the
			// block starts one level deep.
			trigger, depth = true, 1
		}
		prev = k
		if k == ast.SEMI && (!trigger || depth == 0) {
			if cur.start >= 0 {
				cur.end = end
			}
			flush()
			return true
		}
		if cur.start < 0 {
			cur.start = start
		}
		cur.end = end
		if len(head) < 4 {
			head = append(head, k)
			trigger = trigger || isCreateTrigger(head)
		}
		if trigger {
			switch k {
			case ast.BEGIN, ast.CASE:
				depth++
			case ast.END:
				depth = max(0, depth-1)
			}
		}
		return true
	})
	flush()
	return list
}

func isCreateTrigger(head []ast.Token) bool {
	if len(head) < 2 || head[0] != ast.CREATE {
		return false
	}
	if head[1] == ast.TEMP || head[1] == ast.TEMPORARY {
		return len(head) > 2 && head[2] == ast.TRIGGER
	}
	return head[1] == ast.TRIGGER
}

// pickedStatement returns the statement under the cursor. Between statements
// it is the one before the cursor, and before the first one the first.
func pickedStatement(list []stmtRange, cursor int) int {
	i := 0
	for j, s := range list {
		if s.start <= cursor {
			i = j
		}
	}
	return i
}

// startPick lets the user choose which statement of a multi-statement draft
// runs. It reports false when the draft has at most one statement.
func (w *workbench) startPick() bool {
	if len(splitStatements(dialectOf(w.conn), w.input.GetText())) < 2 {
		return false
	}
	w.picking = true
	w.updatePanels()
	return true
}

func (w *workbench) stopPick() {
	if w.picking {
		w.picking = false
		w.updatePanels()
	}
}

func (w *workbench) runPicked() {
	text := w.input.GetText()
	list := splitStatements(dialectOf(w.conn), text)
	w.stopPick()
	if len(list) == 0 {
		return
	}
	_, _, cursor := w.input.GetSelection()
	s := list[pickedStatement(list, cursor)]
	w.submit(text[s.start:s.end])
}

// pickKey handles Enter, F5 and Esc while choosing a statement. Other keys
// keep their meaning; cursor moves change the highlight and edits end it.
func (w *workbench) pickKey(e *tcell.EventKey) bool {
	switch e.Key() {
	case tcell.KeyEnter, tcell.KeyF5:
		w.runPicked()
		return true
	case tcell.KeyEsc:
		w.stopPick()
		return true
	}
	return false
}

var stmtColors = []tcell.Color{tcell.ColorAqua, tcell.ColorLightGreen, tcell.ColorFuchsia, tcell.ColorOrange}

// drawStatements recolors the editor after TextArea has drawn it: each
// statement gets a color, and the picked one is highlighted like a focused
// control. Screen positions come from TextArea's own wrapping through
// Select and GetCursor, then the cursor is put back.
func (w *workbench) drawStatements(screen tcell.Screen) {
	if !w.picking || w.dialog != nil || !w.input.HasFocus() || w.input.HasSelection() {
		return
	}
	text := w.input.GetText()
	list := splitStatements(dialectOf(w.conn), text)
	_, _, cursor := w.input.GetSelection()
	picked := pickedStatement(list, cursor)
	// The moved callback only closes the completion menu, which is already
	// closed while picking.
	defer w.input.Select(cursor, cursor)
	x, y, width, height := w.input.GetInnerRect()
	offset, _ := w.input.GetOffset()
	pos := func(p int) (int, int) {
		w.input.Select(p, p)
		row, col, _, _ := w.input.GetCursor()
		return row - offset, col
	}
	for i, s := range list {
		style := tcell.StyleDefault.Foreground(stmtColors[i%len(stmtColors)])
		if i == picked {
			style = focusedControl
		}
		// Paint line by line so the space after a line end stays blank.
		for a := s.start; a < s.end; {
			b := min(s.end, lineEnd(text, a))
			if b > a {
				r1, c1 := pos(a)
				r2, c2 := pos(b)
				for r := max(r1, 0); r <= min(r2, height-1); r++ {
					left, right := 0, width
					if r == r1 {
						left = c1
					}
					if r == r2 {
						right = min(right, c2)
					}
					for c := left; c < right; c++ {
						ch, comb, _, _ := screen.GetContent(x+c, y+r)
						screen.SetContent(x+c, y+r, ch, comb, style)
					}
				}
			}
			a = b + 1
		}
	}
}
