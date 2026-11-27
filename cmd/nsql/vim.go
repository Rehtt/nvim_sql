package main

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type vimMode int

const (
	vimNormal vimMode = iota
	vimInsert
	vimVisual
	vimVisualLine
)

var vimModeNames = []string{"NORMAL", "INSERT", "VISUAL", "V-LINE"}

// Vim keys for the SQL editor. Positions are byte offsets into the TextArea
// text. y also copies to Neovim registers or the terminal clipboard like the
// result panel; d and c only fill the workbench register used by p.
type vimState struct {
	mode        vimMode
	op          rune // Pending d, c or y.
	g           bool // Pending first g of gg.
	anchor, cur int  // Visual selection ends.
	want        int  // Column kept by j/k plus one, zero when unset.
	wantPos     int  // Cursor position that want belongs to.
	reg         string
	regLines    bool
}

func (w *workbench) setVimMode(mode vimMode) {
	w.vim.mode, w.vim.op, w.vim.g = mode, 0, false
	if mode != vimNormal {
		w.picking = false
	}
	if mode != vimInsert {
		w.closeCompletion()
	}
	w.updatePanels()
}

// vimKey handles keys outside insert mode. It returns false for keys that keep
// their workbench meaning (Tab, F5, F2, Ctrl-C, Esc in normal mode) or their
// TextArea meaning (Shift selection, paging, undo, select all).
func (w *workbench) vimKey(e *tcell.EventKey) bool {
	v := &w.vim
	r := e.Rune()
	shift := e.Modifiers()&tcell.ModShift != 0
	switch e.Key() {
	case tcell.KeyRune:
		if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) != 0 {
			return true
		}
	case tcell.KeyLeft, tcell.KeyRight, tcell.KeyUp, tcell.KeyDown, tcell.KeyHome, tcell.KeyEnd:
		if shift {
			if v.mode != vimNormal {
				w.setVimMode(vimNormal)
			}
			return false
		}
		r = map[tcell.Key]rune{tcell.KeyLeft: 'h', tcell.KeyRight: 'l', tcell.KeyUp: 'k', tcell.KeyDown: 'j', tcell.KeyHome: '0', tcell.KeyEnd: '$'}[e.Key()]
	case tcell.KeyEnter:
		r = 'j'
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		r = 'h'
	case tcell.KeyDelete:
		r = 'x'
	case tcell.KeyEsc:
		switch {
		case v.op != 0 || v.g:
			v.op, v.g = 0, false
		case v.mode != vimNormal:
			w.leaveVisual()
		default:
			return false
		}
		return true
	case tcell.KeyCtrlR:
		w.undo(tcell.KeyCtrlY)
		return true
	case tcell.KeyF5, tcell.KeyTab, tcell.KeyBacktab, tcell.KeyF2, tcell.KeyCtrlC:
		v.op, v.g = 0, false
		return false
	case tcell.KeyPgUp, tcell.KeyPgDn, tcell.KeyCtrlZ, tcell.KeyCtrlY, tcell.KeyCtrlL:
		if v.mode != vimNormal {
			w.setVimMode(vimNormal)
		}
		v.op, v.g = 0, false
		return false
	default:
		return true // Keep TextArea editing shortcuts such as Ctrl-U out of normal mode.
	}
	w.vimRune(r)
	return true
}

func (w *workbench) vimRune(r rune) {
	v := &w.vim
	text := w.input.GetText()
	p := v.cur
	if v.mode == vimNormal {
		_, _, p = w.input.GetSelection()
	}
	if r == 'g' && !v.g {
		v.g = true
		return
	}
	gg := v.g
	v.g = false
	if gg && r != 'g' {
		v.op = 0
		return
	}

	if op := v.op; op != 0 {
		v.op = 0
		if r == op {
			w.vimApply(op, text, p, p, true)
			return
		}
		if c := vimClassAt(text, p); op == 'c' && r == 'w' && c != 0 {
			// cw changes only to the end of the current word, like Vim.
			end := p
			for end < len(text) && vimClassAt(text, end) == c {
				end = nextRune(text, end)
			}
			w.vimApply(op, text, p, end, false)
			return
		}
		target, lines, inclusive, ok := w.vimMotion(text, p, r)
		if !ok {
			return
		}
		if r == 'w' && target > lineEnd(text, p) {
			target = lineEnd(text, p) // dw on the last word stops at the line end.
		}
		a, b := min(p, target), max(p, target)
		if inclusive {
			b = nextRune(text, b)
		}
		w.vimApply(op, text, a, b, lines)
		return
	}

	if target, _, _, ok := w.vimMotion(text, p, r); ok {
		if v.mode == vimNormal {
			target = vimClamp(text, target)
		}
		v.wantPos = target
		if v.mode == vimNormal {
			w.input.Select(target, target)
		} else {
			v.cur = target
			w.paintVisual()
		}
		return
	}

	if v.mode != vimNormal {
		a, b := min(v.anchor, v.cur), max(v.anchor, v.cur)
		lines := v.mode == vimVisualLine
		if !lines {
			b = nextRune(text, b)
		}
		switch r {
		case 'y', 'd', 'x', 'c':
			if r == 'x' {
				r = 'd'
			}
			w.setVimMode(vimNormal)
			w.vimApply(r, text, a, b, lines)
		case 'v', 'V':
			mode := map[rune]vimMode{'v': vimVisual, 'V': vimVisualLine}[r]
			if mode == v.mode {
				w.leaveVisual()
			} else {
				w.setVimMode(mode)
				w.paintVisual()
			}
		case 'o':
			v.anchor, v.cur = v.cur, v.anchor
			w.paintVisual()
		}
		return
	}

	ls, le := lineStart(text, p), lineEnd(text, p)
	switch r {
	case 'i':
		w.input.Select(p, p)
		w.setVimMode(vimInsert)
	case 'a':
		p = min(nextRune(text, p), le)
		w.input.Select(p, p)
		w.setVimMode(vimInsert)
	case 'I':
		p = firstNonBlank(text, ls)
		w.input.Select(p, p)
		w.setVimMode(vimInsert)
	case 'A':
		w.input.Select(le, le)
		w.setVimMode(vimInsert)
	case 'o':
		w.input.Replace(le, le, "\n")
		w.setVimMode(vimInsert)
	case 'O':
		w.input.Replace(ls, ls, "\n")
		w.input.Select(ls, ls)
		w.setVimMode(vimInsert)
	case 'v', 'V':
		v.anchor, v.cur = p, p
		w.setVimMode(map[rune]vimMode{'v': vimVisual, 'V': vimVisualLine}[r])
		w.paintVisual()
	case 'd', 'c', 'y':
		v.op = r
	case 'x', 's':
		if p < le {
			w.vimApply(map[rune]rune{'x': 'd', 's': 'c'}[r], text, p, nextRune(text, p), false)
		} else if r == 's' {
			w.setVimMode(vimInsert)
		}
	case 'X':
		if p > ls {
			w.vimApply('d', text, prevRune(text, p), p, false)
		}
	case 'D', 'C':
		w.vimApply(map[rune]rune{'D': 'd', 'C': 'c'}[r], text, p, le, false)
	case 'p', 'P':
		w.vimPut(text, p, r == 'p')
	case 'u':
		w.undo(tcell.KeyCtrlZ)
	}
}

// vimMotion reports the target of a motion key. Linewise motions select whole
// lines for operators; inclusive motions include the character at the target.
func (w *workbench) vimMotion(text string, p int, r rune) (target int, lines, inclusive, ok bool) {
	v := &w.vim
	ls, le := lineStart(text, p), lineEnd(text, p)
	if r == 'j' || r == 'k' {
		if v.want == 0 || v.wantPos != p {
			v.want = utf8.RuneCountInString(text[ls:p]) + 1
		}
		var start int
		if r == 'j' {
			if le >= len(text) {
				return p, true, false, false
			}
			start = le + 1
		} else {
			if ls == 0 {
				return p, true, false, false
			}
			start = lineStart(text, ls-1)
		}
		target = start
		for i := 1; i < v.want && target < lineEnd(text, start); i++ {
			target = nextRune(text, target)
		}
		return target, true, false, true
	}
	v.want = 0
	switch r {
	case 'h':
		return max(ls, prevRune(text, p)), false, false, true
	case 'l':
		return min(le, nextRune(text, p)), false, false, true
	case '0':
		return ls, false, false, true
	case '^':
		return firstNonBlank(text, ls), false, false, true
	case '$':
		return le, false, false, true
	case 'w':
		return wordForward(text, p), false, false, true
	case 'b':
		return wordBack(text, p), false, false, true
	case 'e':
		return wordEnd(text, p), false, true, true
	case 'g': // gg; a single g is held as pending.
		return firstNonBlank(text, 0), true, false, true
	case 'G':
		return firstNonBlank(text, lineStart(text, len(text))), true, false, true
	}
	return p, false, false, false
}

// vimApply runs operator d, c or y on [a, b). For linewise ranges a and b may
// be anywhere on the first and last line.
func (w *workbench) vimApply(op rune, text string, a, b int, lines bool) {
	v := &w.vim
	cursor := a
	if lines {
		a, b = lineStart(text, a), lineEnd(text, b)
	}
	v.reg, v.regLines = text[a:b], lines
	switch op {
	case 'y':
		w.input.Select(cursor, cursor)
		status, err := copyResult(w.screen, v.reg, lines)
		if err != nil {
			status = "复制失败：" + displayText(err.Error())
		}
		w.flash(status)
	case 'c':
		if a < b {
			w.input.Replace(a, b, "")
		}
		w.input.Select(a, a)
		w.setVimMode(vimInsert)
	case 'd':
		if lines {
			if b < len(text) {
				b++
			} else if a > 0 {
				a--
			}
		}
		if a < b {
			w.input.Replace(a, b, "")
		}
		text = w.input.GetText()
		if lines {
			a = firstNonBlank(text, lineStart(text, a))
		}
		a = vimClamp(text, a)
		w.input.Select(a, a)
	}
}

func (w *workbench) vimPut(text string, p int, after bool) {
	v := &w.vim
	if v.reg == "" {
		return
	}
	if v.regLines {
		at, insert, line := lineStart(text, p), v.reg+"\n", lineStart(text, p)
		if after {
			at = lineEnd(text, p)
			insert, line = "\n"+v.reg, at+1
		}
		w.input.Replace(at, at, insert)
		p = firstNonBlank(w.input.GetText(), line)
		w.input.Select(p, p)
		return
	}
	at := p
	if after && p < lineEnd(text, p) {
		at = nextRune(text, p)
	}
	w.input.Replace(at, at, v.reg)
	_, n := utf8.DecodeLastRuneInString(v.reg)
	w.input.Select(at+len(v.reg)-n, at+len(v.reg)-n)
}

func (w *workbench) undo(key tcell.Key) {
	before := w.input.GetText()
	w.input.InputHandler()(tcell.NewEventKey(key, 0, tcell.ModNone), func(tview.Primitive) {})
	text := w.input.GetText()
	// Like Vim, put the cursor where the restored text starts.
	p := 0
	for p < len(text) && p < len(before) && text[p] == before[p] {
		p++
	}
	for p > 0 && !utf8.RuneStart(text[min(p, len(text)-1)]) {
		p--
	}
	p = vimClamp(text, p)
	w.input.Select(p, p)
}

// leaveInsert moves the cursor back onto the last inserted character.
func (w *workbench) leaveInsert() {
	text := w.input.GetText()
	_, _, p := w.input.GetSelection()
	if !w.input.HasSelection() && p > lineStart(text, p) {
		p = prevRune(text, p)
		w.input.Select(p, p)
	}
	w.setVimMode(vimNormal)
}

func (w *workbench) leaveVisual() {
	p := vimClamp(w.input.GetText(), w.vim.cur)
	w.input.Select(p, p)
	w.setVimMode(vimNormal)
}

func (w *workbench) paintVisual() {
	text := w.input.GetText()
	a, b := min(w.vim.anchor, w.vim.cur), max(w.vim.anchor, w.vim.cur)
	if w.vim.mode == vimVisualLine {
		a, b = lineStart(text, a), lineEnd(text, b)
	} else {
		b = nextRune(text, b)
	}
	w.input.Select(a, b)
}

func lineStart(text string, p int) int {
	return strings.LastIndexByte(text[:p], '\n') + 1
}

func lineEnd(text string, p int) int {
	if i := strings.IndexByte(text[p:], '\n'); i >= 0 {
		return p + i
	}
	return len(text)
}

func firstNonBlank(text string, p int) int {
	for p < len(text) && (text[p] == ' ' || text[p] == '\t') {
		p++
	}
	return p
}

func nextRune(text string, p int) int {
	if p >= len(text) {
		return len(text)
	}
	_, n := utf8.DecodeRuneInString(text[p:])
	return p + n
}

func prevRune(text string, p int) int {
	if p <= 0 {
		return 0
	}
	_, n := utf8.DecodeLastRuneInString(text[:p])
	return p - n
}

// vimClamp keeps the normal-mode cursor on a character instead of past the
// end of a non-empty line.
func vimClamp(text string, p int) int {
	p = min(p, len(text))
	if p == lineEnd(text, p) && p > lineStart(text, p) {
		return prevRune(text, p)
	}
	return p
}

// 0 is blank, 1 is a word character and 2 is other punctuation.
func vimClassAt(text string, p int) int {
	if p >= len(text) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(text[p:])
	switch {
	case unicode.IsSpace(r):
		return 0
	case r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
		return 1
	}
	return 2
}

func wordForward(text string, p int) int {
	if c := vimClassAt(text, p); c != 0 {
		for p < len(text) && vimClassAt(text, p) == c {
			p = nextRune(text, p)
		}
	}
	for p < len(text) && vimClassAt(text, p) == 0 {
		p = nextRune(text, p)
	}
	return p
}

func wordEnd(text string, p int) int {
	p = nextRune(text, p)
	for p < len(text) && vimClassAt(text, p) == 0 {
		p = nextRune(text, p)
	}
	if p >= len(text) {
		return prevRune(text, len(text))
	}
	c := vimClassAt(text, p)
	for q := nextRune(text, p); q < len(text) && vimClassAt(text, q) == c; q = nextRune(text, q) {
		p = q
	}
	return p
}

func wordBack(text string, p int) int {
	p = prevRune(text, p)
	for p > 0 && vimClassAt(text, p) == 0 {
		p = prevRune(text, p)
	}
	if c := vimClassAt(text, p); c != 0 {
		for p > 0 && vimClassAt(text, prevRune(text, p)) == c {
			p = prevRune(text, p)
		}
	}
	return p
}
