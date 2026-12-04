package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"
)

// 完整读取并关闭分页游标后，才允许替换屏幕上的页和草稿。
func (w *workbench) readPreviewPage(ctx context.Context, base string, offset, size int) (*result, historyEntry, error) {
	query := fmt.Sprintf("%s LIMIT %d OFFSET %d", base, size, offset)
	start := time.Now()
	page, err := startQuery(ctx, w.conn, query)
	if err == nil {
		err = page.readAll(ctx)
	}
	entry := newHistoryEntry(query, start, err)
	if err != nil {
		return nil, entry, err
	}
	page.previewSQL = base
	return page, entry, nil
}

// A preview is rebound only after its entire cursor has been read successfully.
func (w *workbench) loadPage(name string, offset, size int, done func(*result)) {
	r := w.result
	w.operate(name, func(ctx context.Context) func() {
		var page *result
		var entry historyEntry
		var err error
		if r != nil {
			if r.previewSQL != "" {
				page, entry, err = w.readPreviewPage(ctx, r.previewSQL, offset, size)
				if err == nil && r.edit != nil && len(r.edit.Changes) > 0 && (page.edit == nil || !reflect.DeepEqual(r.edit.Table, page.edit.Table) || !slices.Equal(r.edit.Fields, page.edit.Fields)) {
					err = fmt.Errorf("表结构已改变，无法重新定位行草稿")
				}
			} else {
				err = r.readPage(ctx, offset, size)
			}
		}
		return func() {
			w.addHistory(entry)
			if err != nil {
				w.status(operationError("读取失败：", err))
				return
			}
			done(page)
		}
	})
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
	w.results[w.resultIndex].result = page
}
