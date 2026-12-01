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

// maxVimCount keeps a mistyped count from looping for a long time.
const maxVimCount = 9999

// Vim keys for the SQL editor. Positions are byte offsets into the TextArea
// text. y also copies to Neovim registers or the terminal clipboard like the
// result panel; d and c only fill the workbench register used by p.
type vimState struct {
	mode           vimMode
	op             rune   // Pending d, c or y.
	g              bool   // Pending first g of gg.
	obj            rune   // Pending i or a of a text object.
	count, opCount int    // Counts typed before and after the operator, zero when absent.
	keys           []rune // Keys of the pending command, without counts.
	anchor, cur    int    // Visual selection ends.
	want           int    // Column kept by j/k plus one, zero when unset.
	wantPos        int    // Cursor position that want belongs to.
	reg            string
	regLines       bool

	last     vimChange  // Repeated by '.'.
	pending  *vimChange // Change still in insert mode.
	insBase  string     // Text when insert mode started.
	insCount int        // Times i, a, I, A, o and O repeat the inserted text.
	insLines bool       // o and O repeat the text on new lines.
}

// vimChange is a normal-mode change. A count of zero means none was typed;
// text is what the change inserted before Esc.
type vimChange struct {
	keys  []rune
	count int
	text  string
}

func (v *vimState) reset() {
	v.op, v.g, v.obj, v.count, v.opCount, v.keys = 0, false, 0, 0, 0, nil
}

func (v *vimState) waiting() bool {
	return v.op != 0 || v.g || v.obj != 0 || v.count > 0 || v.opCount > 0
}

func (w *workbench) setVimMode(mode vimMode) {
	w.vim.mode = mode
	w.vim.reset()
	if mode != vimNormal {
		w.picking = false
	}
	if mode == vimInsert {
		w.vim.insBase, w.vim.insCount, w.vim.insLines = w.input.GetText(), 1, false
	} else {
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
			v.reset()
			return false
		}
		r = map[tcell.Key]rune{tcell.KeyLeft: 'h', tcell.KeyRight: 'l', tcell.KeyUp: 'k', tcell.KeyDown: 'j', tcell.KeyHome: '0', tcell.KeyEnd: '$'}[e.Key()]
		if r == '0' { // Home is a motion, never part of a count.
			v.opCount = 0
			if v.op == 0 {
				v.count = 0
			}
		}
	case tcell.KeyEnter:
		r = 'j'
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		r = 'h'
	case tcell.KeyDelete:
		r = 'x'
	case tcell.KeyEsc:
		switch {
		case v.mode != vimNormal:
			w.leaveVisual()
		case v.waiting():
			v.reset()
		default:
			return false
		}
		return true
	case tcell.KeyCtrlR:
		n := max(1, v.count)
		v.reset()
		for range n {
			w.undo(tcell.KeyCtrlY)
		}
		return true
	case tcell.KeyF5, tcell.KeyTab, tcell.KeyBacktab, tcell.KeyF2, tcell.KeyCtrlC:
		v.reset()
		return false
	case tcell.KeyPgUp, tcell.KeyPgDn, tcell.KeyCtrlZ, tcell.KeyCtrlY, tcell.KeyCtrlL:
		if v.mode != vimNormal {
			w.setVimMode(vimNormal)
		}
		v.reset()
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
	if r >= '1' && r <= '9' || r == '0' && (v.op == 0 && v.count > 0 || v.opCount > 0) {
		if v.g || v.obj != 0 {
			v.reset()
			return
		}
		n := &v.count
		if v.op != 0 {
			n = &v.opCount
		}
		*n = min(*n*10+int(r-'0'), maxVimCount)
		return
	}
	v.keys = append(v.keys, r)
	count, counted := min(max(1, v.count)*max(1, v.opCount), maxVimCount), v.count > 0 || v.opCount > 0
	if obj := v.obj; obj != 0 {
		keys, op, mode := v.keys, v.op, v.mode
		v.reset()
		a, b, ok := textObject(text, p, r, obj == 'a', count)
		switch {
		case !ok:
		case op != 0:
			w.vimApply(op, text, a, b, false)
			if mode == vimNormal {
				w.recordChange(keys, count, counted)
			}
		case b > a:
			v.anchor, v.cur = a, prevRune(text, b)
			if v.mode == vimVisualLine {
				w.setVimMode(vimVisual)
			}
			w.paintVisual()
		}
		return
	}
	if r == 'g' && !v.g {
		v.g = true
		return
	}
	gg := v.g
	v.g = false
	if gg && r != 'g' {
		v.reset()
		return
	}
	if !gg && (r == 'i' || r == 'a') && (v.op != 0 || v.mode != vimNormal) {
		v.obj = r
		return
	}
	keys, op, mode := v.keys, v.op, v.mode
	v.reset()
	w.vimCommand(text, p, r, op, count, counted)
	if mode == vimNormal {
		w.recordChange(keys, count, counted)
	}
}

// recordChange remembers a normal-mode change for '.'. Changes that end in
// insert mode are completed by leaveInsert with the inserted text.
func (w *workbench) recordChange(keys []rune, count int, counted bool) {
	v := &w.vim
	if v.op != 0 || len(keys) == 0 || !strings.ContainsRune("dcxXsDCpPoOiaIA", keys[0]) {
		return
	}
	c := vimChange{keys: keys}
	if counted {
		c.count = count
	}
	if v.mode == vimInsert {
		v.pending = &c
	} else {
		v.last, v.pending = c, nil
	}
}

// vimCommand runs a complete command. op is a pending operator, and count is
// at least one.
func (w *workbench) vimCommand(text string, p int, r, op rune, count int, counted bool) {
	v := &w.vim
	if op != 0 {
		if r == op {
			q := p
			for i := 1; i < count && lineEnd(text, q) < len(text); i++ {
				q = lineEnd(text, q) + 1
			}
			w.vimApply(op, text, p, q, true)
			return
		}
		if c := vimClassAt(text, p); op == 'c' && r == 'w' && c != 0 {
			// cw changes only to the end of the word, like Vim's ce.
			end := p
			for end < len(text) && vimClassAt(text, end) == c {
				end = nextRune(text, end)
			}
			for i := 1; i < count && end < len(text); i++ {
				end = nextRune(text, wordEnd(text, prevRune(text, end)))
			}
			w.vimApply(op, text, p, end, false)
			return
		}
		target, last, lines, inclusive, ok := w.vimMotion(text, p, r, count, counted)
		if !ok {
			return
		}
		if r == 'w' && target > lineEnd(text, last) {
			target = lineEnd(text, last) // dw on the last word of a line stops at the line end.
		}
		a, b := min(p, target), max(p, target)
		if inclusive {
			b = nextRune(text, b)
		}
		w.vimApply(op, text, a, b, lines)
		return
	}

	if target, _, _, _, ok := w.vimMotion(text, p, r, count, counted); ok {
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
	insert := func(at int) {
		w.input.Select(at, at)
		w.setVimMode(vimInsert)
		v.insCount, v.insLines = count, r == 'o' || r == 'O'
	}
	switch r {
	case 'i':
		insert(p)
	case 'a':
		insert(min(nextRune(text, p), le))
	case 'I':
		insert(firstNonBlank(text, ls))
	case 'A':
		insert(le)
	case 'o':
		w.input.Replace(le, le, "\n")
		insert(le + 1)
	case 'O':
		w.input.Replace(ls, ls, "\n")
		insert(ls)
	case 'v', 'V':
		v.anchor, v.cur = p, p
		w.setVimMode(map[rune]vimMode{'v': vimVisual, 'V': vimVisualLine}[r])
		w.paintVisual()
	case 'd', 'c', 'y':
		v.op, v.count, v.keys = r, map[bool]int{true: count}[counted], []rune{r}
	case 'x', 's':
		end := p
		for i := 0; i < count && end < le; i++ {
			end = nextRune(text, end)
		}
		if p < le {
			w.vimApply(map[rune]rune{'x': 'd', 's': 'c'}[r], text, p, end, false)
		} else if r == 's' {
			w.setVimMode(vimInsert)
		}
	case 'X':
		start := p
		for i := 0; i < count && start > ls; i++ {
			start = prevRune(text, start)
		}
		if start < p {
			w.vimApply('d', text, start, p, false)
		}
	case 'D', 'C':
		end := le
		for i := 1; i < count && end < len(text); i++ {
			end = lineEnd(text, end+1)
		}
		w.vimApply(map[rune]rune{'D': 'd', 'C': 'c'}[r], text, p, end, false)
	case 'p', 'P':
		w.vimPut(text, p, r == 'p', count)
	case 'u':
		for range count {
			w.undo(tcell.KeyCtrlZ)
		}
	case '.':
		if v.last.keys != nil {
			c := v.last
			if counted {
				c.count = count
			}
			w.repeatChange(c)
		}
	}
}

// repeatChange replays the keys of a change, then types its inserted text.
func (w *workbench) repeatChange(c vimChange) {
	v := &w.vim
	v.reset()
	v.count = c.count
	for _, r := range c.keys {
		w.vimRune(r)
	}
	if v.mode == vimInsert {
		_, _, p := w.input.GetSelection()
		if c.text != "" {
			w.input.Replace(p, p, c.text)
		}
		w.leaveInsert()
	}
}

// vimMotion reports the target of a motion key repeated count times, and the
// position before the last step. Linewise motions select whole lines for
// operators; inclusive motions include the character at the target.
func (w *workbench) vimMotion(text string, p int, r rune, count int, counted bool) (target, last int, lines, inclusive, ok bool) {
	v := &w.vim
	ls := lineStart(text, p)
	switch r {
	case 'j', 'k':
		if v.want == 0 || v.wantPos != p {
			v.want = utf8.RuneCountInString(text[ls:p]) + 1
		}
		start := ls
		for range count {
			if r == 'j' {
				if lineEnd(text, start) >= len(text) {
					break
				}
				start = lineEnd(text, start) + 1
			} else {
				if start == 0 {
					break
				}
				start = lineStart(text, start-1)
			}
		}
		if start == ls {
			return p, p, true, false, false
		}
		target = start
		for i := 1; i < v.want && target < lineEnd(text, start); i++ {
			target = nextRune(text, target)
		}
		return target, p, true, false, true
	case 'g', 'G': // gg; a single g is held as pending. With a count both go to that line.
		start := 0
		switch {
		case counted:
			start = lineNumber(text, count)
		case r == 'G':
			start = lineStart(text, len(text))
		}
		v.want = 0
		return firstNonBlank(text, start), p, true, false, true
	case '0':
		v.want = 0
		return ls, p, false, false, true
	case '^':
		v.want = 0
		return firstNonBlank(text, ls), p, false, false, true
	case 'h', 'l', '$', 'w', 'b', 'e':
	default:
		return p, p, false, false, false
	}
	v.want = 0
	target = p
	for i := range count {
		last = target
		switch r {
		case 'h':
			target = max(lineStart(text, target), prevRune(text, target))
		case 'l':
			target = min(lineEnd(text, target), nextRune(text, target))
		case '$':
			if i > 0 && target < len(text) {
				target++
			}
			target = lineEnd(text, target)
		case 'w':
			target = wordForward(text, target)
		case 'b':
			target = wordBack(text, target)
		case 'e':
			target = wordEnd(text, target)
		}
	}
	return target, last, false, r == 'e', true
}

// lineNumber returns the start of one-based line n, or of the last line.
func lineNumber(text string, n int) int {
	start := 0
	for i := 1; i < n && lineEnd(text, start) < len(text); i++ {
		start = lineEnd(text, start) + 1
	}
	return start
}

// textObject returns the range [a, b) of iw, aw, i", a", i', a', i`, a`, i(,
// a(, i[, a[, i{ and a{ around p. Quoted strings stay on the cursor line and
// treat a doubled quote as an escaped one, as SQL does. count selects outer
// bracket pairs.
func textObject(text string, p int, kind rune, around bool, count int) (a, b int, ok bool) {
	ls, le := lineStart(text, p), lineEnd(text, p)
	blank := func(i int) bool { return text[i] == ' ' || text[i] == '\t' }
	switch kind {
	case 'w':
		if p >= le {
			return 0, 0, false
		}
		c := vimClassAt(text, p)
		a, b = p, p
		for a > ls && vimClassAt(text, prevRune(text, a)) == c {
			a = prevRune(text, a)
		}
		for b < le && vimClassAt(text, b) == c {
			b = nextRune(text, b)
		}
		if around {
			if c == 0 { // aw on blanks takes the following word.
				if b < le {
					next := vimClassAt(text, b)
					for b < le && vimClassAt(text, b) == next {
						b = nextRune(text, b)
					}
				}
			} else if b < le && blank(b) {
				for b < le && blank(b) {
					b++
				}
			} else {
				for a > ls && blank(a-1) {
					a--
				}
			}
		}
		return a, b, true
	case '"', '\'', '`':
		q := byte(kind)
		for i := ls; i < le; i++ {
			if text[i] != q {
				continue
			}
			open, j := i, i+1
			for ; j < le; j++ {
				if text[j] == q {
					if j+1 < le && text[j+1] == q {
						j++
						continue
					}
					break
				}
			}
			if j >= le {
				return 0, 0, false
			}
			if p <= j {
				if !around {
					return open + 1, j, true
				}
				a, b = open, j+1
				if b < le && blank(b) {
					for b < le && blank(b) {
						b++
					}
				} else {
					for a > ls && blank(a-1) {
						a--
					}
				}
				return a, b, true
			}
			i = j
		}
		return 0, 0, false
	}
	pairs := map[rune]string{'(': "()", ')': "()", 'b': "()", '[': "[]", ']': "[]", '{': "{}", '}': "{}", 'B': "{}"}
	pair, found := pairs[kind]
	if !found || len(text) == 0 {
		return 0, 0, false
	}
	open, close := pair[0], pair[1]
	o, from := -1, min(p, len(text)-1)
	for n := 0; n < count; n++ {
		depth, at := 0, -1
		for i := from; i >= 0; i-- {
			if text[i] == close && !(n == 0 && i == p) {
				depth++
			} else if text[i] == open {
				if depth == 0 {
					at = i
					break
				}
				depth--
			}
		}
		if at < 0 {
			break
		}
		o, from = at, at-1
		if from < 0 {
			break
		}
	}
	if o < 0 {
		return 0, 0, false
	}
	depth := 0
	for c := o + 1; c < len(text); c++ {
		if text[c] == open {
			depth++
		} else if text[c] == close {
			if depth == 0 {
				if around {
					return o, c + 1, true
				}
				return o + 1, c, true
			}
			depth--
		}
	}
	return 0, 0, false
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

func (w *workbench) vimPut(text string, p int, after bool, count int) {
	v := &w.vim
	if v.reg == "" {
		return
	}
	if v.regLines {
		reg := strings.Repeat(v.reg+"\n", count-1) + v.reg
		at, insert, line := lineStart(text, p), reg+"\n", lineStart(text, p)
		if after {
			at = lineEnd(text, p)
			insert, line = "\n"+reg, at+1
		}
		w.input.Replace(at, at, insert)
		p = firstNonBlank(w.input.GetText(), line)
		w.input.Select(p, p)
		return
	}
	at, reg := p, strings.Repeat(v.reg, count)
	if after && p < lineEnd(text, p) {
		at = nextRune(text, p)
	}
	w.input.Replace(at, at, reg)
	_, n := utf8.DecodeLastRuneInString(reg)
	w.input.Select(at+len(reg)-n, at+len(reg)-n)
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

// leaveInsert repeats the inserted text for a count, records the change for
// '.', and moves the cursor back onto the last inserted character.
func (w *workbench) leaveInsert() {
	v := &w.vim
	if c := v.pending; c != nil {
		v.pending = nil
		c.text = insertedText(v.insBase, w.input.GetText())
		if v.insCount > 1 && c.text != "" {
			_, _, p := w.input.GetSelection()
			rep := c.text
			if v.insLines {
				rep = "\n" + rep
			}
			w.input.Replace(p, p, strings.Repeat(rep, v.insCount-1))
		}
		v.last = *c
	}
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

// insertedText is the text added between before and after, found by trimming
// their common prefix and suffix on character boundaries.
func insertedText(before, after string) string {
	p := 0
	for p < len(before) && p < len(after) && before[p] == after[p] {
		p++
	}
	for p > 0 && p < len(after) && !utf8.RuneStart(after[p]) {
		p--
	}
	s := 0
	for s < len(before)-p && s < len(after)-p && before[len(before)-1-s] == after[len(after)-1-s] {
		s++
	}
	for s > 0 && !utf8.RuneStart(after[len(after)-s]) {
		s--
	}
	return after[p : len(after)-s]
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
