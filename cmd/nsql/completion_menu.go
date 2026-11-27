package main

import (
	"strings"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-runewidth"
	"github.com/rivo/tview"
)

type completionMenu struct {
	word     wordRange
	items    []completionItem
	selected int
}

func (w *workbench) closeCompletion() {
	if len(w.completion.items) == 0 {
		return
	}
	w.completion = completionMenu{}
	w.updatePanels()
}

func (w *workbench) showCompletion() {
	w.closeCompletion()
	if w.input.HasSelection() {
		return
	}
	_, cursor, _ := w.input.GetSelection()
	word, items := completeSQL(w.input.GetText(), cursor, &w.catalog)
	if len(items) == 0 {
		return
	}
	w.completion = completionMenu{word: word, items: items}
	w.updatePanels()
}

// Let TextArea finish its normal edit before reading the new byte position.
// Navigation, undo, paste and mouse selections dismiss a previous menu.
func (w *workbench) completionKey(e *tcell.EventKey) bool {
	if e.Key() == tcell.KeyCtrlSpace || (e.Key() == tcell.KeyRune && e.Rune() == ' ' && e.Modifiers()&tcell.ModCtrl != 0) {
		w.showCompletion()
		return true
	}
	menu := &w.completion
	if len(menu.items) > 0 && e.Modifiers() == tcell.ModNone {
		switch e.Key() {
		case tcell.KeyUp:
			menu.selected = max(0, menu.selected-1)
			return true
		case tcell.KeyDown:
			menu.selected = min(len(menu.items)-1, menu.selected+1)
			return true
		case tcell.KeyEnter, tcell.KeyTab:
			item, word := menu.items[menu.selected], menu.word
			w.closeCompletion()
			w.input.Replace(word.start, word.end, item.insert)
			return true
		case tcell.KeyEsc:
			w.closeCompletion()
			w.leaveInsert()
			return true
		}
	}
	w.closeCompletion()
	switch e.Key() {
	case tcell.KeyRune, tcell.KeyBackspace, tcell.KeyBackspace2, tcell.KeyDelete:
		if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) != 0 {
			return false
		}
		w.input.InputHandler()(e, func(p tview.Primitive) { w.app.SetFocus(p) })
		r := e.Rune()
		if e.Key() != tcell.KeyRune || unicode.IsLetter(r) || unicode.IsDigit(r) || r >= 128 || strings.ContainsRune(" .(,=\"[`_$", r) {
			w.showCompletion()
		}
		return true
	}
	return false
}

func (item completionItem) description() string {
	return displayText(strings.TrimSpace(item.label + "  " + item.kind + "  " + item.source + " " + item.decl))
}

func (w *workbench) drawCompletion(screen tcell.Screen) {
	menu := &w.completion
	if len(menu.items) == 0 || w.dialog != nil || !w.input.HasFocus() || w.input.HasSelection() {
		return
	}
	x, y, width, height := w.input.GetInnerRect()
	row, _, _, col := w.input.GetCursor()
	offset, _ := w.input.GetOffset() // TextArea uses wrapped screen rows.
	row -= offset
	if row < 0 || row >= height || col >= width {
		return
	}
	x, y = x+col, y+row
	sw, sh := screen.Size()
	rows := min(6, len(menu.items))
	below, above := sh-2-y, y-1
	if rows <= below || below >= above {
		rows = min(rows, below)
		y++
	} else {
		rows = min(rows, above)
		y -= rows
	}
	if rows <= 0 || sw < 3 {
		return
	}
	top := max(0, menu.selected-rows+1)
	labels := make([]string, rows)
	width = 0
	for i := range labels {
		labels[i] = menu.items[top+i].description()
		width = max(width, runewidth.StringWidth(labels[i])+2)
	}
	width = min(width, sw)
	x = min(x, sw-width)
	for i, label := range labels {
		fg, bg := tcell.ColorWhite, tcell.ColorDarkSlateGray
		if top+i == menu.selected {
			fg, bg = tcell.ColorBlack, focusColor
		}
		style := tcell.StyleDefault.Background(bg).Foreground(fg)
		for j := 0; j < width; j++ {
			screen.SetContent(x+j, y+i, ' ', nil, style)
		}
		tview.Print(screen, tview.Escape(runewidth.Truncate(label, width-2, "…")), x+1, y+i, width-2, tview.AlignLeft, fg)
	}
}
