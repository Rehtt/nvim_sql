package main

import (
	"fmt"
	"reflect"
	"slices"
	"time"
)

// 完整读取并关闭分页游标后，才允许替换屏幕上的页和草稿。
func (w *workbench) readPreviewPage(base string, offset, size int) (*result, error) {
	query := fmt.Sprintf("%s LIMIT %d OFFSET %d", base, size, offset)
	start := time.Now()
	page, err := startQuery(w.conn, query)
	if err == nil {
		err = page.readAll()
	}
	w.record(query, start, err)
	if err != nil {
		return nil, err
	}
	page.previewSQL = base
	if old := w.result; old != nil && old.edit != nil && len(old.edit.Changes) > 0 {
		if page.edit == nil || !reflect.DeepEqual(old.edit.Table, page.edit.Table) || !slices.Equal(old.edit.Fields, page.edit.Fields) {
			return nil, fmt.Errorf("表结构已改变，无法重新定位行草稿")
		}
	}
	return page, nil
}

func (w *workbench) setPreviewPage(page *result, offset int) {
	old := w.result
	if w.selection != nil && !slices.Equal(old.columns, page.columns) {
		w.clearSelection()
	}
	if old.edit != nil && len(old.edit.Changes) > 0 {
		old.edit.RebindPage(page.edit)
		page.edit = old.edit
	}
	w.result, w.start = page, offset
}
