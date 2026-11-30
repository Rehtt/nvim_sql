package main

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// Forms reapply their field colors on each draw. Set the input style after
// that, just before the input field paints its text and cursor.
func styleInputFocus(field *tview.InputField) {
	field.SetDrawFunc(func(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
		style := tcell.StyleDefault
		if field.HasFocus() {
			style = focusedControl
		}
		field.SetFieldStyle(style)
		return x, y, width, height
	})
}

// Labels should leave mouse focus on the last interactive control.
func hintView() *tview.TextView {
	v := tview.NewTextView()
	v.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		return action, nil
	})
	return v
}

type dialog struct {
	frame         *tview.Flex
	status        *tview.TextView
	form          *tview.Form
	parent        *dialog
	returnFocus   tview.Primitive
	onEscape      func()
	width, height int
}

func (d *dialog) center(width, height int) {
	w, h := min(d.width, width), min(d.height, height)
	d.frame.SetRect((width-w)/2, (height-h)/2, w, h)
}

// A wide character drawn in column x-1 of the page below owns column x as
// well, and tcell then skips whatever the dialog puts there (its left border).
// Blank such characters before the dialog is drawn.
func clearWideBefore(screen tcell.Screen, x, y, height int) {
	if x <= 0 {
		return
	}
	for row := y; row < y+height; row++ {
		if _, _, _, width := screen.GetContent(x-1, row); width > 1 {
			screen.SetContent(x-1, row, ' ', nil, tcell.StyleDefault)
		}
	}
}

func (d *dialog) menuOpen() bool {
	if d.form != nil {
		for i := 0; i < d.form.GetFormItemCount(); i++ {
			if menu, ok := d.form.GetFormItem(i).(*tview.DropDown); ok && menu.IsOpen() {
				return true
			}
		}
	}
	return false
}

func (w *workbench) openDialog(title string, body tview.Primitive, hint string, width, height int) {
	w.clearSelection()
	status := hintView().SetText(hint)
	frame := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(body, 0, 1, true).AddItem(status, 2, 0, false)
	// Flex is transparent by default. Clear the area behind the dialog, including its padding.
	frame.Box = tview.NewBox()
	frame.SetBorder(true).SetBorderPadding(0, 0, 1, 1).SetBorderColor(tcell.ColorAqua).
		SetTitleColor(tcell.ColorAqua).SetTitle(" [::b]" + tview.Escape(displayText(title)) + " ")
	form, _ := body.(*tview.Form)
	w.dialog = &dialog{frame: frame, status: status, form: form, parent: w.dialog, returnFocus: w.app.GetFocus(), onEscape: w.back, width: width, height: height}
	w.updatePanels()
	w.app.SetRoot(frame, false)
}

func (w *workbench) back() {
	d := w.dialog
	w.dialog = d.parent
	if w.dialog == nil {
		w.app.SetRoot(w.layout, true)
	} else {
		w.app.SetRoot(w.dialog.frame, false)
	}
	w.app.SetFocus(d.returnFocus)
}

func (w *workbench) closeDialogs() {
	for w.dialog != nil {
		w.back()
	}
}

func configureButtons(app *tview.Application, f *tview.Form) {
	style := tcell.StyleDefault.Background(tview.Styles.PrimitiveBackgroundColor)
	f.SetButtonStyle(style.Foreground(tview.Styles.PrimaryTextColor)).
		SetButtonActivatedStyle(focusedControl)
	count := f.GetButtonCount()
	for i := 0; i < count; i++ {
		f.GetButton(i).SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
			if ev.Modifiers() != tcell.ModNone {
				return ev
			}
			var next int
			switch ev.Key() {
			case tcell.KeyLeft:
				next = (i + count - 1) % count
			case tcell.KeyRight:
				next = (i + 1) % count
			default:
				return ev
			}
			app.SetFocus(f.SetFocus(f.GetFormItemCount() + next))
			return nil
		})
	}
}

func configureForm(app *tview.Application, f *tview.Form) {
	configureButtons(app, f)
	f.SetItemPadding(0).SetFieldBackgroundColor(tview.Styles.PrimitiveBackgroundColor)
	for i := 0; i < f.GetFormItemCount(); i++ {
		switch item := f.GetFormItem(i).(type) {
		case *tview.InputField:
			styleInputFocus(item)
		case *tview.Checkbox:
			item.SetUncheckedString(" □ ").SetCheckedString(" ✓ ")
			// Form.Draw resets checkbox activation colors along with the field colors.
			item.SetDrawFunc(func(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
				item.SetActivatedStyle(focusedControl)
				return x, y, width, height
			})
		case *tview.DropDown:
			item.SetFocusedStyle(focusedControl).SetListStyles(dropdownList, focusedControl).
				SetTextOptions("", "", "", " ▾", "")
		}
	}
	f.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		key := ev.Key()
		if ev.Modifiers() != tcell.ModNone || (key != tcell.KeyUp && key != tcell.KeyDown) {
			return ev
		}
		if i, _ := f.GetFocusedItemIndex(); i >= 0 {
			if menu, ok := f.GetFormItem(i).(*tview.DropDown); ok && menu.IsOpen() {
				return ev
			}
		}
		if key == tcell.KeyUp {
			return tcell.NewEventKey(tcell.KeyBacktab, 0, tcell.ModNone)
		}
		return tcell.NewEventKey(tcell.KeyTab, 0, tcell.ModNone)
	})
}

func (w *workbench) sqlPreview(queries []string, apply func()) {
	sqlView := tview.NewTextView().SetText(strings.Join(queries, "\n")).ScrollToBeginning()
	sqlView.SetBorderPadding(1, 0, 0, 0)
	// Keep the preview buttons active when the user clicks the SQL to read it.
	sqlView.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if action == tview.MouseLeftDown {
			return action, nil
		}
		return action, ev
	})
	actions := tview.NewForm().AddButton("返回修改", w.back).AddButton("应用", apply)
	configureButtons(w.app, actions)

	actions.SetBorderPadding(0, 0, 0, 0)
	page := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(sqlView, 0, 1, false).AddItem(actions, 2, 0, true)
	page.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		switch ev.Key() {
		case tcell.KeyUp, tcell.KeyDown, tcell.KeyPgUp, tcell.KeyPgDn, tcell.KeyHome, tcell.KeyEnd:
			sqlView.InputHandler()(ev, nil)
			return nil
		}
		return ev
	})
	w.openDialog("SQL 预览", page, "↑↓ / PgUp / PgDn 滚动  ←→ / Tab 选按钮  Enter 确认  Esc 返回", 72, 18)
}
