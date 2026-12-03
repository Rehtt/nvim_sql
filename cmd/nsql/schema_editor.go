package main

import (
	"context"
	"nvim_sql/internal/db"

	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type schemaEditor struct {
	w             *workbench
	table         string
	comment       string
	cols          []db.ColumnDef
	selected      int
	originalTable string
	original      *db.TableDef // Existing columns occupy a fixed prefix of the draft.
	focusCol      int          // One-based index to select after applying, or zero for the table.
}

func (e *schemaEditor) existing() int {
	if e.original == nil {
		return 0
	}
	return len(e.original.Columns)
}

func (e *schemaEditor) show(title string, f *tview.Form) {
	configureForm(e.w.app, f)
	e.w.openDialog(title, f, "↑↓ / Tab 切换  ←→ 选按钮  Enter 确认  Esc 返回", 68, f.GetFormItemCount()+10)
}

func (e *schemaEditor) edit(node *tview.TreeNode) {
	var table db.Relation
	var selected *db.Column
	switch obj := node.GetReference().(type) {
	case db.Relation:
		table = obj
	case columnNode:
		table, selected = obj.table, &obj.column
	}
	if table.Kind != "table" {
		e.w.footer.SetText("请选择 main 库中的普通表或它的列")
		return
	}
	def, err := e.w.schemaEditor().TableDef(table.Name)
	if err != nil {
		e.w.footer.SetText("读取表定义失败：" + displayText(err.Error()))
		return
	}
	if len(def.Columns) == 0 {
		e.w.footer.SetText("找不到表，请刷新结构树")
		return
	}
	e.originalTable, e.table, e.comment, e.original = table.Name, table.Name, def.Comment, &def
	e.cols = slices.Clone(def.Columns)
	for i, c := range def.Columns {
		if selected != nil && selected.Name == c.Name {
			e.selected = i
		}
	}
	e.tableForm(selected != nil)
}

// readOnlyColumn edits an existing column whose definition the full form
// cannot reproduce, so only its name and comment can change.
func (e *schemaEditor) readOnlyColumn(i int) {
	c := e.cols[i]
	f := tview.NewForm().AddInputField("列名", c.Name, 0, nil, func(s string) { c.Name = s })
	f.AddInputField("注释", c.Comment, 0, nil, func(s string) { c.Comment = s })
	f.AddButton("保存列", func() {
		if err := e.w.schemaEditor().CheckColumn(c, false); err != nil {
			e.w.dialog.status.SetText(err.Error())
			return
		}
		e.cols[i] = c
		e.focusCol = i + 1
		e.tableForm(true)
	})
	f.AddButton("返回草稿", e.w.back)
	e.show("修改列 · 仅列名和注释（定义含表单不支持的子句）", f)
}

func (e *schemaEditor) previewDraft() {
	var queries []string
	var err error
	var col string
	if e.original != nil {
		draft := db.TableDef{Comment: e.comment, Columns: e.cols}
		queries, err = e.w.schemaEditor().AlterTableSQL(e.originalTable, *e.original, e.table, draft)
		if e.focusCol > 0 && !e.cols[e.focusCol-1].Drop {
			col = e.cols[e.focusCol-1].Name
		}
	} else {
		var query string
		query, err = e.w.schemaEditor().CreateTableSQL(e.table, db.TableDef{Comment: e.comment, Columns: e.cols})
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
	f.AddInputField("表注释", e.comment, 0, nil, func(s string) { e.comment = s })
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
		if i < e.existing() {
			if e.cols[i].Drop {
				d.status.SetText("已标记删除，按 Del 取消")
				return
			}
			if e.cols[i].ReadOnly {
				e.readOnlyColumn(i)
			} else {
				e.columnForm(e.cols[i], i)
			}
			return
		}
		actions := tview.NewForm().AddButton("修改", edit).AddButton("删除", remove)
		configureForm(e.w.app, actions)
		actions.SetBorderPadding(0, 0, 1, 1)
		e.w.openDialog("列操作 · "+e.cols[i].Name, actions, "←→ 选择操作  Enter 确认  Esc 返回列表", 48, 8)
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
				e.columnForm(db.ColumnDef{Decl: "TEXT"}, -1)
				return nil
			case 'm':
				if e.canMove() {
					e.moveColumn(list)
				}
				return nil
			}
		case tcell.KeyDelete:
			switch {
			case e.selected < e.existing():
				e.cols[e.selected].Drop = !e.cols[e.selected].Drop
				list.SetItemText(e.selected, e.columnLabel(e.selected), "")
				d.status.SetText(e.listHint())
			case len(e.cols) > 0:
				remove()
			}
			return nil
		}
		return ev
	})

	configureForm(e.w.app, f)
	f.SetBorderPadding(0, 0, 1, 1)
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(f, 4, 0, true).AddItem(list, 0, 1, false)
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
	e.w.openDialog(title, body, formHint, 72, 19)
	d = e.w.dialog
	if focusList {
		e.w.app.SetFocus(list)
	}
}

func (e *schemaEditor) canMove() bool {
	return e.selected >= e.existing() && len(e.cols)-e.existing() >= 2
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
	if e.selected < e.existing() {
		if e.cols[e.selected].Drop {
			actions += "  Del 取消删除"
		} else {
			actions += "  Enter 修改  Del 删除"
		}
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
	mark := ""
	if c.Drop {
		mark = "[删除] "
	}
	label := fmt.Sprintf("%d. %s%s  %s", i+1, mark, displayText(c.Name), displayText(c.Decl))
	if c.Comment != "" {
		label += "  -- " + displayText(c.Comment)
	}
	return label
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
		if to >= e.existing() && to < len(e.cols) {
			e.cols[from], e.cols[to] = e.cols[to], e.cols[from]
			list.SetItemText(from, e.columnLabel(from), "").SetItemText(to, e.columnLabel(to), "")
			list.SetCurrentItem(to)
		}
		return nil
	})
}

func (e *schemaEditor) columnForm(c db.ColumnDef, index int) {
	// Existing columns are rebuilt with a full definition; appended ones use ADD COLUMN.
	add := e.original != nil && (index < 0 || index >= e.existing())
	columnTypes := e.w.schemaEditor().ColumnTypes()
	f := tview.NewForm().AddInputField("列名", c.Name, 0, nil, func(s string) { c.Name = s })
	types := append(slices.Clone(columnTypes), "自定义")
	typeIndex := slices.Index(columnTypes, c.Decl)
	custom := tview.NewInputField().SetLabel("自定义类型")
	if typeIndex < 0 {
		typeIndex = len(columnTypes)
		custom.SetText(c.Decl)
	}
	f.AddDropDown("类型", types, typeIndex, func(s string, i int) {
		typeIndex = i
		c.Decl = s
		custom.SetDisabled(i != len(columnTypes))
	}).AddFormItem(custom)
	if !add {
		f.AddCheckbox("PRIMARY KEY", c.Primary, func(v bool) { c.Primary = v })
		f.AddCheckbox("UNIQUE", c.Unique, func(v bool) { c.Unique = v })
	}
	f.AddCheckbox("NOT NULL", c.NotNull, func(v bool) { c.NotNull = v })
	defaults := []string{"无默认值", "NULL", "文本", "数字"}
	if !add {
		defaults = append(defaults, "CURRENT_TIMESTAMP")
	}
	value := tview.NewInputField().SetLabel("默认值内容").SetText(c.Value)
	f.AddDropDown("默认值", defaults, int(c.DefaultKind), func(_ string, i int) {
		c.DefaultKind = db.DefaultKind(i)
		value.SetDisabled(c.DefaultKind != db.TextDefault && c.DefaultKind != db.NumberDefault)
	}).AddFormItem(value)
	f.AddInputField("注释", c.Comment, 0, nil, func(s string) { c.Comment = s })
	title := "建表 · 列定义"
	switch {
	case add:
		title = "改表 · 新增列定义"
	case e.original != nil:
		title = "改表 · 修改列定义"
	}
	f.AddButton("保存列", func() {
		if typeIndex == len(columnTypes) {
			c.Decl = custom.GetText()
		}
		c.Value = value.GetText()
		if err := e.w.schemaEditor().CheckColumn(c, add); err != nil {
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
			old := w.result
			w.result = nil
			w.start = 0
			w.operate("应用表结构中", func(ctx context.Context) func() {
				old.close()
				start := time.Now()
				err := w.schemaEditor().ApplyDDL(ctx, queries)
				entry := newHistoryEntry(strings.Join(queries, ";\n"), start, err)
				return func() {
					w.addHistory(entry)
					if err != nil {
						msg := operationError("执行失败：", err)
						w.source = "结构修改"
						w.message(msg)
						w.back()
						w.status(msg)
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
					w.status("已应用")
				}
			})
		})
	})
}

func (w *workbench) selectObject(table, col string) {
	for _, group := range w.tree.GetRoot().GetChildren() {
		for _, node := range group.GetChildren() {
			if node.GetReference().(db.Relation).Name != table {
				continue
			}
			w.tree.SetCurrentNode(node)
			if col == "" {
				return
			}
			w.expand(node)
			for _, child := range node.GetChildren() {
				if child.GetReference().(columnNode).column.Name == col {
					w.tree.SetCurrentNode(child)
					return
				}
			}
			return
		}
	}
}
