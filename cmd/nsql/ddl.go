package main

import (
	"context"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func (w *workbench) showDDL(relation db.Relation) {
	reader, ok := w.conn.(db.DDLReader)
	if !ok {
		w.footer.SetText(w.conn.Name() + " 暂不支持查看 DDL")
		return
	}
	w.operate("读取 DDL 中", func(ctx context.Context) func() {
		text, err := reader.DDL(ctx, relation)
		return func() {
			if err != nil {
				w.showError(err)
				return
			}
			w.ddlDialog(relation.Name, text)
		}
	})
}

func (w *workbench) ddlDialog(name, text string) {
	const hint = "↑↓ / PgUp / PgDn 滚动  y 复制  Esc 返回"
	view := tview.NewTextView().SetText(text).ScrollToBeginning()
	view.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() != tcell.KeyRune || e.Rune() != 'y' {
			return e
		}
		status, err := copyResult(w.screen, text, false)
		if err != nil {
			status = "复制失败：" + displayText(err.Error())
		}
		w.dialog.status.SetText(hint + "\n" + status)
		return nil
	})
	w.openDialog("DDL："+name, view, hint, 100, 30)
}
