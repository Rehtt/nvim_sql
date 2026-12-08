package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func displayCell(d *db.RowDraft, row, field int, text string) string {
	c := d.ByRow[row]
	if c == nil {
		return text
	}
	col := d.Fields[field]
	if _, filled := c.Values[col]; row < 0 && !filled {
		text = "（默认）"
		if col < 0 || d.Table.Columns[col].Generated {
			text = "（计算）"
		}
	}
	if field == 0 {
		switch {
		case c.Deleted:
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
		w.table.Select(i+1, firstDataColumn+field)
	}
}
func (w *workbench) rowKey(ev *tcell.EventKey) bool {
	d := w.result.edit
	switch ev.Rune() {
	case 'n':
		w.newRowForm(nil, -1)
		return true
	case 'p':
		if len(d.Changes) == 0 {
			w.footer.SetText("没有待应用的数据修改")
		} else {
			w.rowPreview(nil)
		}
		return true
	}
	cursor, ok := w.cursor()
	if !ok {
		return false
	}
	field := cursor.col
	row, col := w.pageRows[cursor.row-1], d.Fields[field]
	c := d.ByRow[row]
	switch ev.Key() {
	case tcell.KeyDelete:
		w.clearSelection()
		if err := d.ToggleDelete(row); err != nil {
			w.footer.SetText(err.Error())
			return true
		}
	case tcell.KeyEnter:
		if row < 0 {
			w.newRowForm(c, col)
			return true
		}
		if _, err := d.KeyFor(row); err != nil {
			w.footer.SetText(err.Error())
			return true
		}
		if col < 0 || d.Table.Columns[col].Generated {
			w.footer.SetText("计算字段和生成列只读")
			return true
		}
		if c != nil && c.Deleted {
			w.footer.SetText("按 Del 取消删除后可修改字段")
			return true
		}
		value := d.Original[row][col]
		if c != nil {
			if v, ok := c.Values[col]; ok {
				value = v
			}
		}
		w.valueForm(d.Table.Columns[col], value, true, func(v any) {
			if err := d.Set(row, col, v); err != nil {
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
		d.Undo(row)
	}
	w.redrawRow(row, field)
	return true
}

func (w *workbench) leaveRows(next func()) {
	if w.result == nil || w.result.edit == nil || len(w.result.edit.Changes) == 0 {
		next()
		return
	}
	d := w.result.edit
	actions := tview.NewForm().AddButton("返回编辑", func() { w.closeDialogs(); w.focus(resultPanel) }).
		AddButton("预览并应用", func() { w.back(); w.rowPreview(next) }).
		AddButton("放弃后继续", func() { w.back(); d.Discard(); next() })
	configureForm(w.app, actions)
	w.openDialog(fmt.Sprintf("%s · 有 %d 行草稿", d.Table.Name, len(d.Changes)), actions, "←→ / Tab 选操作  Enter 确认  Esc 返回", 66, 8)
}

func (w *workbench) rowPreview(next func()) {
	r := w.result
	d := r.edit
	batch := d.Batch()
	queries := make([]string, len(batch))
	for i, c := range batch {
		queries[i] = w.rowEditor().RowSQL(d, c)
	}
	w.sqlPreview(queries, func() {
		w.operate("应用行修改中", func(ctx context.Context) func() {
			if r.rows != nil {
				r.truncated = true
				r.close()
			}
			start := time.Now()
			err := w.rowEditor().ApplyRows(ctx, d, batch)
			entry := newHistoryEntry(strings.Join(queries, ";\n"), start, err)
			return func() {
				w.addHistory(entry)
				if err != nil {
					w.status(operationError("应用失败：", err))
					return
				}
				d.Discard()
				w.back()
				if next != nil {
					next()
					return
				}
				if r.previewSQL != "" {
					w.loadPage("已应用，刷新中", 0, w.cfg.PageSize, func(page *result) { w.setPreviewPage(page, 0); w.drawPage(); w.status("已应用") })
				} else {
					w.executeQuery(r.query, w.source, nil, true)
				}
			}
		})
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
func (w *workbench) valueForm(col db.Column, v any, present bool, save func(any)) {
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
			switch strings.ToUpper(col.Decl) {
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
	configureForm(w.app, f)
	w.openDialog("编辑字段 · "+col.Name, f, "Enter 保存输入  Tab 切换类型或按钮  Esc 取消", 64, 11)
	field.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEnter {
			accept()
			return nil
		}
		return ev
	})
}

func (w *workbench) newRowForm(existing *db.RowChange, selected int) {
	d := w.result.edit
	values := make(map[int]any)
	if existing != nil {
		values = maps.Clone(existing.Values)
	}
	grid := tview.NewTable().SetFixed(1, 0).SetSelectable(true, false).SetSelectedStyle(focusedControl)
	grid.SetCell(0, 0, tview.NewTableCell("字段").SetSelectable(false)).SetCell(0, 1, tview.NewTableCell("值").SetSelectable(false))
	var cols []int
	draw := func(i int) {
		text := "（默认）"
		if v, ok := values[cols[i]]; ok {
			text = w.rowEditor().Literal(v)
		}
		grid.SetCell(i+1, 1, tview.NewTableCell(tview.Escape(text)))
	}
	for j, c := range d.Table.Columns {
		if c.Generated {
			continue
		}
		cols = append(cols, j)
		i := len(cols) - 1
		grid.SetCell(i+1, 0, tview.NewTableCell(tview.Escape(displayText(c.Name))))
		draw(i)
	}
	grid.Select(max(0, slices.Index(cols, selected))+1, 0)
	grid.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		i, _ := grid.GetSelection()
		i--
		if ev.Key() == tcell.KeyF5 {
			var id int
			if existing == nil {
				id = d.Add(w.start, values)
			} else {
				existing.Values = values
				id = existing.Row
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
			w.valueForm(d.Table.Columns[col], v, ok, func(v any) { values[col] = v; draw(i) })
			return nil
		case tcell.KeyDelete:
			delete(values, col)
			draw(i)
			return nil
		}
		return ev
	})
	w.openDialog("新增行 · "+d.Table.Name, grid, "↑↓ 选字段  Enter 填写  Del 恢复默认  F5 存入草稿  Esc 取消", 72, 18)
}
