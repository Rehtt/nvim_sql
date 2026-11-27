package main

import (
	"fmt"
	"slices"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type schemaEditor struct {
	w             *workbench
	table         string
	cols          []columnDef
	selected      int
	originalTable string
	original      []column // Existing columns occupy a fixed prefix of the draft.
	focusCol      int      // One-based index to select after applying, or zero for the table.
}

func (e *schemaEditor) show(title string, f *tview.Form) {
	e.w.configureForm(f)
	e.w.openDialog(title, f, "↑↓ / Tab 切换  ←→ 选按钮  Enter 确认  Esc 返回", 68, f.GetFormItemCount()+10)
}

func (e *schemaEditor) edit(node *tview.TreeNode) {
	var table relation
	var selected *column
	switch obj := node.GetReference().(type) {
	case relation:
		table = obj
	case columnNode:
		table, selected = obj.table, &obj.column
	}
	if table.kind != "table" {
		e.w.footer.SetText("请选择 main 库中的普通表或它的列")
		return
	}
	cols, err := columns(e.w.conn, table.name)
	if err != nil {
		e.w.footer.SetText("读取列失败：" + displayText(err.Error()))
		return
	}
	if len(cols) == 0 {
		e.w.footer.SetText("找不到表，请刷新结构树")
		return
	}
	e.originalTable, e.table, e.original = table.name, table.name, cols
	for i, c := range cols {
		e.cols = append(e.cols, columnDef{name: c.name, decl: c.decl})
		if selected != nil && selected.name == c.name {
			e.selected = i
		}
	}
	e.tableForm(selected != nil)
}

func (e *schemaEditor) renameColumn(i int) {
	name := e.cols[i].name
	f := tview.NewForm().AddInputField("列名", name, 0, nil, func(s string) { name = s })
	f.AddButton("保存列", func() {
		if err := checkName(name); err != nil {
			e.w.dialog.status.SetText(err.Error())
			return
		}
		e.cols[i].name = name
		e.focusCol = i + 1
		e.tableForm(true)
	})
	e.show("重命名列", f)
}

func (e *schemaEditor) previewDraft() {
	var queries []string
	var err error
	var col string
	if e.original != nil {
		queries, err = alterTableSQL(e.w.conn, e.originalTable, e.table, e.original, e.cols)
		if e.focusCol > 0 {
			col = e.cols[e.focusCol-1].name
		}
	} else {
		var query string
		query, err = createTableSQL(e.table, e.cols)
		queries = []string{query}
	}
	if err != nil {
		e.w.dialog.status.SetText(err.Error())
		return
	}
	if len(queries) == 0 {
		e.w.dialog.status.SetText("没有待应用的修改")
		return
	}
	e.preview(queries, e.table, col)
}

func (e *schemaEditor) tableForm(focusList bool) {
	e.w.closeDialogs()
	f := tview.NewForm().AddInputField("表名", e.table, 0, nil, func(s string) { e.table = s })
	edit := func() {
		e.w.back()
		e.columnForm(e.cols[e.selected], e.selected)
	}
	remove := func() {
		switch {
		case e.focusCol == e.selected+1:
			e.focusCol = 0
		case e.focusCol > e.selected+1:
			e.focusCol--
		}
		e.cols = slices.Delete(e.cols, e.selected, e.selected+1)
		e.selected = max(0, min(e.selected, len(e.cols)-1))
		e.tableForm(true)
	}
	f.AddButton("预览 SQL", e.previewDraft)
	list := tview.NewList().ShowSecondaryText(false).SetUseStyleTags(false, false).SetWrapAround(false)
	list.SetBorder(true).SetTitle(" 草稿列 ")
	const formHint = "↑↓ 进入草稿列  Tab 切换  Enter 确认  Esc 返回"
	var d *dialog
	list.SetFocusFunc(func() {
		styleFocusBorder(list.Box, "草稿列", true)
		if d != nil {
			d.status.SetText(e.listHint())
		}
	})
	list.SetBlurFunc(func() {
		styleFocusBorder(list.Box, "草稿列", false)
		if d != nil {
			d.status.SetText(formHint)
		}
	})
	list.SetSelectedStyle(focusedControl).SetSelectedFocusOnly(true).SetHighlightFullLine(true)
	for i := range e.cols {
		list.AddItem(e.columnLabel(i), "", 0, nil)
	}
	list.SetCurrentItem(e.selected).SetChangedFunc(func(i int, _, _ string, _ rune) {
		e.selected = i
		if list.HasFocus() && d.frame.GetInputCapture() == nil {
			d.status.SetText(e.listHint())
		}
	})
	list.SetSelectedFunc(func(i int, _, _ string, _ rune) {
		e.selected = i
		if i < len(e.original) {
			e.renameColumn(i)
			return
		}
		actions := tview.NewForm().AddButton("修改", edit).AddButton("删除", remove)
		e.w.configureForm(actions)
		actions.SetBorderPadding(0, 0, 1, 1)
		e.w.openDialog("列操作 · "+e.cols[i].name, actions, "←→ 选择操作  Enter 确认  Esc 返回列表", 48, 8)
	})
	list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Modifiers() != tcell.ModNone {
			return ev
		}
		switch ev.Key() {
		case tcell.KeyUp:
			if list.GetCurrentItem() <= 0 {
				e.w.app.SetFocus(f.SetFocus(0))
				return nil
			}
		case tcell.KeyRune:
			switch ev.Rune() {
			case 'n':
				e.columnForm(columnDef{decl: "TEXT"}, -1)
				return nil
			case 'm':
				if e.canMove() {
					e.moveColumn(list)
				}
				return nil
			}
		case tcell.KeyDelete:
			if len(e.cols) > 0 && e.selected >= len(e.original) {
				remove()
			}
			return nil
		}
		return ev
	})

	e.w.configureForm(f)
	f.SetBorderPadding(0, 0, 1, 1)
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(f, 3, 0, true).AddItem(list, 0, 1, false)
	body.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Modifiers() != tcell.ModNone && ev.Key() != tcell.KeyBacktab {
			return ev
		}
		field, button := f.GetFocusedItemIndex()
		switch ev.Key() {
		case tcell.KeyUp, tcell.KeyDown:
			if f.HasFocus() {
				e.w.app.SetFocus(list)
				return nil
			}
		case tcell.KeyTab:
			if button == f.GetButtonCount()-1 {
				e.w.app.SetFocus(list)
				return nil
			}
			if list.HasFocus() {
				e.w.app.SetFocus(f.SetFocus(0))
				return nil
			}
		case tcell.KeyBacktab:
			if field == 0 {
				e.w.app.SetFocus(list)
				return nil
			}
			if list.HasFocus() {
				e.w.app.SetFocus(f.SetFocus(f.GetFormItemCount() + f.GetButtonCount() - 1))
				return nil
			}
		}
		return ev
	})
	title := "新建表"
	if e.original != nil {
		title = "修改表"
	}
	e.w.openDialog(title, body, formHint, 72, 18)
	d = e.w.dialog
	if focusList {
		e.w.app.SetFocus(list)
	}
}

func (e *schemaEditor) canMove() bool {
	return e.selected >= len(e.original) && len(e.cols)-len(e.original) >= 2
}

func (e *schemaEditor) listHint() string {
	nav := "↑↓ 选列"
	switch {
	case len(e.cols) <= 1:
		nav = "↑ 返回表名"
	case e.selected == 0:
		nav = "↑ 返回表名  ↓ 选列"
	case e.selected == len(e.cols)-1:
		nav = "↑ 选列"
	}
	actions := "n 添加"
	if e.selected < len(e.original) {
		actions += "  Enter 改列名"
	} else if len(e.cols) > 0 {
		actions += "  Enter 操作  Del 删除"
		if e.canMove() {
			actions += "  m 移动"
		}
	}
	return nav + "  Tab 切换  Esc 返回\n" + actions
}

func (e *schemaEditor) columnLabel(i int) string {
	c := e.cols[i]
	return fmt.Sprintf("%d. %s  %s", i+1, displayText(c.name), displayText(c.decl))
}

func (e *schemaEditor) moveColumn(list *tview.List) {
	d := e.w.dialog
	original, start := slices.Clone(e.cols), e.selected
	finish := func() {
		d.frame.SetInputCapture(nil)
		d.frame.SetMouseCapture(nil)
		d.onEscape = e.w.back
		d.status.SetText(e.listHint())
	}
	d.onEscape = func() {
		e.cols = original
		for i := range e.cols {
			list.SetItemText(i, e.columnLabel(i), "")
		}
		list.SetCurrentItem(start)
		finish()
	}
	d.status.SetText("↑↓ 移动　Enter 确认　Esc 取消")
	d.frame.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		return action, nil
	})
	d.frame.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		from := e.selected
		to := from
		switch ev.Key() {
		case tcell.KeyUp:
			to--
		case tcell.KeyDown:
			to++
		case tcell.KeyEnter:
			if start != e.selected {
				e.focusCol = e.selected + 1
			}
			finish()
			return nil
		default:
			return nil
		}
		if to >= len(e.original) && to < len(e.cols) {
			e.cols[from], e.cols[to] = e.cols[to], e.cols[from]
			list.SetItemText(from, e.columnLabel(from), "").SetItemText(to, e.columnLabel(to), "")
			list.SetCurrentItem(to)
		}
		return nil
	})
}

func (e *schemaEditor) columnForm(c columnDef, index int) {
	add := e.original != nil
	f := tview.NewForm().AddInputField("列名", c.name, 0, nil, func(s string) { c.name = s })
	types := append(slices.Clone(columnTypes), "自定义")
	typeIndex := slices.Index(columnTypes, c.decl)
	custom := tview.NewInputField().SetLabel("自定义类型")
	if typeIndex < 0 {
		typeIndex = len(columnTypes)
		custom.SetText(c.decl)
	}
	f.AddDropDown("类型", types, typeIndex, func(s string, i int) {
		typeIndex = i
		c.decl = s
		custom.SetDisabled(i != len(columnTypes))
	}).AddFormItem(custom)
	if !add {
		f.AddCheckbox("PRIMARY KEY", c.primary, func(v bool) { c.primary = v })
		f.AddCheckbox("UNIQUE", c.unique, func(v bool) { c.unique = v })
	}
	f.AddCheckbox("NOT NULL", c.notNull, func(v bool) { c.notNull = v })
	defaults := []string{"无默认值", "NULL", "文本", "数字"}
	if !add {
		defaults = append(defaults, "CURRENT_TIMESTAMP")
	}
	value := tview.NewInputField().SetLabel("默认值内容").SetText(c.value)
	f.AddDropDown("默认值", defaults, int(c.defaultKind), func(_ string, i int) {
		c.defaultKind = defaultKind(i)
		value.SetDisabled(c.defaultKind != textDefault && c.defaultKind != numberDefault)
	}).AddFormItem(value)
	title := "建表 · 列定义"
	if add {
		title = "改表 · 新增列定义"
	}
	f.AddButton("保存列", func() {
		if typeIndex == len(columnTypes) {
			c.decl = custom.GetText()
		}
		c.value = value.GetText()
		if _, err := c.sql(add); err != nil {
			e.w.dialog.status.SetText(err.Error())
			return
		}
		if index < 0 {
			index = len(e.cols)
			e.cols = append(e.cols, c)
		} else {
			e.cols[index] = c
		}
		e.selected, e.focusCol = index, index+1
		e.tableForm(true)
	})
	f.AddButton("返回草稿", e.w.back)
	e.show(title, f)
}

func (e *schemaEditor) preview(queries []string, table, col string) {
	w := e.w
	w.sqlPreview(queries, func() {
		w.leaveRows(func() {
			w.result.close()
			w.result = nil
			w.start = 0
			if err := applyDDL(w.conn, queries); err != nil {
				msg := "执行失败：" + displayText(err.Error())
				w.source = "结构修改"
				w.message(msg)
				w.back()
				e.w.dialog.status.SetText(msg)
				return
			}
			w.closeDialogs()
			w.source = "结构修改"
			w.message("执行成功")
			if err := w.refresh(true); err != nil {
				w.message("已应用，刷新失败：" + displayText(err.Error()))
				return
			}
			w.selectObject(table, col)
		})
	})
}

func (w *workbench) selectObject(table, col string) {
	for _, group := range w.tree.GetRoot().GetChildren() {
		for _, node := range group.GetChildren() {
			if node.GetReference().(relation).name != table {
				continue
			}
			w.tree.SetCurrentNode(node)
			if col == "" {
				return
			}
			w.expand(node)
			for _, child := range node.GetChildren() {
				if child.GetReference().(columnNode).column.name == col {
					w.tree.SetCurrentNode(child)
					return
				}
			}
			return
		}
	}
}
