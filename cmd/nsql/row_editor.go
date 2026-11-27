package main

import (
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (d *rowDraft) displayCell(row, field int, text string) string {
	c := d.byRow[row]
	if c == nil {
		return text
	}
	col := d.fields[field]
	if _, filled := c.values[col]; row < 0 && !filled {
		text = "（默认）"
		if col < 0 || d.table.columns[col].generated {
			text = "（计算）"
		}
	}
	if field == 0 {
		switch {
		case c.deleted:
			return "− 待删 " + text
		case row < 0:
			return "+ 新增 " + text
		default:
			return "* 修改 " + text
		}
	}
	return text
}
func (w *workbench) redrawRow(row, field int) {
	w.drawPage()
	if i := slices.Index(w.pageRows, row); i >= 0 {
		w.table.Select(i+1, field)
	}
}
func (w *workbench) rowKey(ev *tcell.EventKey) bool {
	d := w.result.edit
	switch ev.Rune() {
	case 'n':
		w.newRowForm(nil, -1)
		return true
	case 'p':
		if len(d.changes) == 0 {
			w.footer.SetText("没有待应用的数据修改")
		} else {
			w.rowPreview(nil)
		}
		return true
	}
	i, field := w.table.GetSelection()
	if i <= 0 || i > len(w.pageRows) || field < 0 || field >= len(d.fields) {
		return false
	}
	row, col := w.pageRows[i-1], d.fields[field]
	c := d.byRow[row]
	switch ev.Key() {
	case tcell.KeyDelete:
		w.clearSelection()
		if err := d.toggleDelete(row); err != nil {
			w.footer.SetText(err.Error())
			return true
		}
	case tcell.KeyEnter:
		if row < 0 {
			w.newRowForm(c, col)
			return true
		}
		if _, err := d.keyFor(row); err != nil {
			w.footer.SetText(err.Error())
			return true
		}
		if col < 0 || d.table.columns[col].generated {
			w.footer.SetText("计算字段和生成列只读")
			return true
		}
		if c != nil && c.deleted {
			w.footer.SetText("按 Del 取消删除后可修改字段")
			return true
		}
		value := d.original[row][col]
		if c != nil {
			if v, ok := c.values[col]; ok {
				value = v
			}
		}
		w.valueForm(d.table.columns[col], value, true, func(v any) {
			if err := d.set(row, col, v); err != nil {
				w.footer.SetText(err.Error())
				return
			}
			w.redrawRow(row, field)
		})
		return true
	default:
		if ev.Rune() != 'u' {
			return false
		}
		w.clearSelection()
		d.undo(row)
	}
	w.redrawRow(row, field)
	return true
}

func (w *workbench) leaveRows(next func()) {
	if w.result == nil || w.result.edit == nil || len(w.result.edit.changes) == 0 {
		next()
		return
	}
	d := w.result.edit
	actions := tview.NewForm().AddButton("返回编辑", func() { w.closeDialogs(); w.focus(resultPanel) }).
		AddButton("预览并应用", func() { w.back(); w.rowPreview(next) }).
		AddButton("放弃后继续", func() { w.back(); d.changes = nil; clear(d.byRow); next() })
	w.configureForm(actions)
	w.openDialog(fmt.Sprintf("%s · 有 %d 行草稿", d.table.name, len(d.changes)), actions, "←→ / Tab 选操作  Enter 确认  Esc 返回", 66, 8)
}

func (w *workbench) rowPreview(next func()) {
	r := w.result
	d := r.edit
	batch := d.batch()
	queries := make([]string, len(batch))
	for i, c := range batch {
		queries[i] = d.statement(c, valueSQL)
	}
	w.sqlPreview(queries, func() {
		if r.rows != nil {
			r.truncated = true
			r.close()
		}
		if err := d.apply(w.conn, batch); err != nil {
			w.dialog.status.SetText("应用失败：" + displayText(err.Error()))
			return
		}
		w.back()
		if next != nil {
			next()
			return
		}
		w.runQuery(r.query, w.source)
	})
}

var cellTypes = []string{"文本", "整数", "实数", "十六进制 BLOB", "NULL"}

func editValue(kind int, text string) (any, error) {
	switch kind {
	case 0:
		return text, nil
	case 1:
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("请输入 64 位十进制整数")
		}
		return n, nil
	case 2:
		n, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || math.IsNaN(n) {
			return nil, fmt.Errorf("请输入有效的实数")
		}
		return n, nil
	case 3:
		b, err := hex.DecodeString(strings.TrimSpace(text))
		if err != nil {
			return nil, fmt.Errorf("每个字节需要两位十六进制数字")
		}
		return b, nil
	default:
		return nil, nil
	}
}
func (w *workbench) valueForm(col editColumn, v any, present bool, save func(any)) {
	var kind int
	var text string
	switch x := v.(type) {
	case int64:
		kind, text = 1, strconv.FormatInt(x, 10)
	case float64:
		kind, text = 2, strconv.FormatFloat(x, 'g', -1, 64)
	case []byte:
		kind, text = 3, hex.EncodeToString(x)
	case string:
		text = x
	case nil:
		if present {
			kind = 4
		} else {
			switch strings.ToUpper(col.decl) {
			case "INTEGER", "INT":
				kind = 1
			case "REAL", "FLOAT", "DOUBLE":
				kind = 2
			case "BLOB":
				kind = 3
			}
		}
	}
	field := tview.NewInputField().SetLabel("值").SetText(text)
	f := tview.NewForm().AddFormItem(field)
	f.AddDropDown("存储类型", cellTypes, kind, func(_ string, i int) { kind = i; field.SetDisabled(i == 4) })
	accept := func() {
		value, err := editValue(kind, field.GetText())
		if err != nil {
			w.dialog.status.SetText(err.Error())
			return
		}
		w.back()
		save(value)
	}
	f.AddButton("保存", accept)
	w.configureForm(f)
	w.openDialog("编辑字段 · "+col.name, f, "Enter 保存输入  Tab 切换类型或按钮  Esc 取消", 64, 11)
	field.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEnter {
			accept()
			return nil
		}
		return ev
	})
}

func (w *workbench) newRowForm(existing *rowChange, selected int) {
	d := w.result.edit
	values := make(map[int]any)
	if existing != nil {
		values = maps.Clone(existing.values)
	}
	grid := tview.NewTable().SetFixed(1, 0).SetSelectable(true, false).SetSelectedStyle(focusedControl)
	grid.SetCell(0, 0, tview.NewTableCell("字段").SetSelectable(false)).SetCell(0, 1, tview.NewTableCell("值").SetSelectable(false))
	var cols []int
	draw := func(i int) {
		text := "（默认）"
		if v, ok := values[cols[i]]; ok {
			text = valueSQL(v)
		}
		grid.SetCell(i+1, 1, tview.NewTableCell(tview.Escape(text)))
	}
	for j, c := range d.table.columns {
		if c.generated {
			continue
		}
		cols = append(cols, j)
		i := len(cols) - 1
		grid.SetCell(i+1, 0, tview.NewTableCell(tview.Escape(displayText(c.name))))
		draw(i)
	}
	grid.Select(max(0, slices.Index(cols, selected))+1, 0)
	grid.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		i, _ := grid.GetSelection()
		i--
		if ev.Key() == tcell.KeyF5 {
			var id int
			if existing == nil {
				id = d.add(w.start, values)
			} else {
				existing.values = values
				id = existing.row
			}
			w.back()
			w.redrawRow(id, 0)
			return nil
		}
		if i < 0 || i >= len(cols) {
			return ev
		}
		col := cols[i]
		switch ev.Key() {
		case tcell.KeyEnter:
			v, ok := values[col]
			w.valueForm(d.table.columns[col], v, ok, func(v any) { values[col] = v; draw(i) })
			return nil
		case tcell.KeyDelete:
			delete(values, col)
			draw(i)
			return nil
		}
		return ev
	})
	w.openDialog("新增行 · "+d.table.name, grid, "↑↓ 选字段  Enter 填写  Del 恢复默认  F5 存入草稿  Esc 取消", 72, 18)
}
