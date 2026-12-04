package main

import (
	"strings"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-runewidth"
	"github.com/rivo/tview"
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
	w.pickSelected = 0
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
	w.stopPick()
	text := w.input.GetText()
	if w.pickSelected == 0 {
		list := splitStatements(dialectOf(w.conn), text)
		if len(list) == 0 {
			return
		}
		_, _, cursor := w.input.GetSelection()
		s := list[pickedStatement(list, cursor)]
		text = text[s.start:s.end]
	}
	w.submit(text)
}

// Other keys dismiss the menu before their usual editor or workbench action.
func (w *workbench) pickKey(e *tcell.EventKey) bool {
	key := e.Key()
	if key == tcell.KeyRune && e.Modifiers() == tcell.ModNone && w.vim.mode == vimNormal {
		switch e.Rune() {
		case 'k':
			key = tcell.KeyUp
		case 'j':
			key = tcell.KeyDown
		}
	}
	switch key {
	case tcell.KeyEnter, tcell.KeyF5:
		w.runPicked()
		return true
	case tcell.KeyEsc:
		w.stopPick()
		return true
	}
	if e.Modifiers() == tcell.ModNone {
		switch key {
		case tcell.KeyUp:
			w.pickSelected = 0
			return true
		case tcell.KeyDown:
			w.pickSelected = 1
			return true
		}
	}
	w.stopPick()
	return false
}

const (
	statementMenuTitle = "语句"
	allStatements      = "全部语句"
	statementMenuRows  = 3
)

var statementBackground = tcell.NewHexColor(0x183322)

func (w *workbench) statementMenuRect(screen tcell.Screen, label string) (x, y, width int) {
	x, y, width, height := w.input.GetInnerRect()
	sw, sh := screen.Size()
	if width <= 0 || height <= 0 || sw-x < 3 || sh < statementMenuRows+2 {
		return 0, 0, 0
	}
	row, col, _, _ := w.input.GetCursor()
	offset, _ := w.input.GetOffset()
	y += min(max(row-offset, 0), height-1)
	if sh-2-y >= statementMenuRows {
		y++
	} else {
		y = max(1, y-statementMenuRows)
	}
	// Keep the left edge out of the editor's line number and execution gutter.
	menuWidth := min(sw-x, max(runewidth.StringWidth(label), runewidth.StringWidth(allStatements))+2)
	return min(x+min(col, width-1), sw-menuWidth), y, menuWidth
}

func statementLabel(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func (w *workbench) drawStatementPick(screen tcell.Screen) {
	if !w.picking || w.dialog != nil || !w.input.HasFocus() || w.input.HasSelection() {
		return
	}
	text := w.input.GetText()
	list := splitStatements(dialectOf(w.conn), text)
	if len(list) == 0 {
		return
	}
	_, _, cursor := w.input.GetSelection()
	picked := pickedStatement(list, cursor)
	s := list[picked]
	if w.pickSelected == 0 {
		list = list[picked : picked+1]
	}
	w.drawStatements(screen, text, list, cursor)

	label := statementLabel(text[s.start:s.end])
	x, y, width := w.statementMenuRect(screen, label)
	if width == 0 {
		return
	}
	clearWideBefore(screen, x, y, statementMenuRows)
	for i, label := range [...]string{statementMenuTitle, label, allStatements} {
		fg, bg := tcell.ColorWhite, tcell.ColorDarkSlateGray
		if i == w.pickSelected+1 {
			fg, bg = tcell.ColorBlack, focusColor
		}
		style := tcell.StyleDefault.Foreground(fg).Background(bg)
		for col := x; col < x+width; col++ {
			screen.SetContent(col, y+i, ' ', nil, style)
		}
		align := tview.AlignLeft
		if i == 0 {
			align = tview.AlignCenter
		}
		tview.Print(screen, tview.Escape(runewidth.Truncate(label, width-2, "…")), x+1, y+i, width-2, align, fg)
	}
}

func (w *workbench) pickMouse(ev *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
	switch action {
	case tview.MouseLeftUp:
		// Keep the release available to tview's click detection.
		return ev, tview.MouseConsumed
	case tview.MouseLeftDown, tview.MouseLeftClick, tview.MouseLeftDoubleClick:
		text := w.input.GetText()
		list := splitStatements(dialectOf(w.conn), text)
		if len(list) > 0 {
			_, _, cursor := w.input.GetSelection()
			s := list[pickedStatement(list, cursor)]
			x, y, width := w.statementMenuRect(w.screen, statementLabel(text[s.start:s.end]))
			mx, my := ev.Position()
			if mx >= x && mx < x+width && my >= y && my < y+statementMenuRows {
				if action != tview.MouseLeftDown && my > y {
					w.pickSelected = my - y - 1
					w.runPicked()
				}
				return nil, tview.MouseConsumed
			}
		}
		if action == tview.MouseLeftDown {
			w.stopPick()
		}
	case tview.MouseScrollUp, tview.MouseScrollDown:
		w.stopPick()
	}
	return ev, action
}

// Change only the background of statement text, using TextArea's own wrapping
// to map byte offsets to screen rows.
func (w *workbench) drawStatements(screen tcell.Screen, text string, list []stmtRange, cursor int) {
	defer w.input.Select(cursor, cursor)
	x, y, width, height := w.input.GetInnerRect()
	offset, _ := w.input.GetOffset()
	pos := func(p int) (int, int) {
		w.input.Select(p, p)
		row, col, _, _ := w.input.GetCursor()
		return row - offset, col
	}
	for _, s := range list {
		// Paint line by line so the space after a line end stays blank.
		for a := s.start; a < s.end; {
			b := min(s.end, lineEnd(text, a))
			if b > a {
				r1, c1 := pos(a)
				if r1 >= height {
					return
				}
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
						ch, comb, style, _ := screen.GetContent(x+c, y+r)
						screen.SetContent(x+c, y+r, ch, comb, style.Background(statementBackground))
					}
				}
			}
			a = b + 1
		}
	}
}
