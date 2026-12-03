package main

import (
	"context"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// focusField tabs through the open form until the field with label has focus.
func (u *terminalTest) focusField(t *testing.T, label string) {
	t.Helper()
	for range 20 {
		u.sync(t)
		if item, ok := u.w.app.GetFocus().(tview.FormItem); ok && item.GetLabel() == label {
			return
		}
		u.key(tcell.KeyTab)
	}
	t.Fatalf("field %s not reachable", label)
}

func TestMySQLCompositeKeyWorkbench(t *testing.T) {
	conn, _ := mysqlTestConn(t)
	w := newTestWorkbench(conn, "", config{PageSize: 10})
	w.submit("CREATE TABLE pairs (a INT, b INT, note VARCHAR(20), PRIMARY KEY (b, a))")
	w.submit("INSERT INTO pairs VALUES (1, 2, 'other'), (1, 1, 'target'), (2, 1, 'other')")
	node := w.tree.GetCurrentNode()
	w.previewNode(node)
	if w.result == nil || w.result.edit == nil || len(w.result.data) != 3 || w.result.cellValue(0, 2) != "target" {
		t.Fatalf("preview: %s", w.table.GetCell(0, 0).Text)
	}
	e := schemaEditor{w: w}
	e.edit(node)
	if w.dialog == nil || !strings.Contains(w.dialog.frame.GetTitle(), "修改表") || len(e.cols) != 3 {
		t.Fatalf("table editor: %s", w.footer.GetText(false))
	}
	w.back()
	d := w.result.edit
	if err := d.Set(0, 2, "updated"); err != nil {
		t.Fatal(err)
	}
	if err := conn.ApplyRows(context.Background(), d, d.Batch()); err != nil {
		t.Fatal(err)
	}
	var notes string
	if err := conn.QueryRowContext(context.Background(), "SELECT GROUP_CONCAT(note ORDER BY b, a) FROM pairs").Scan(&notes); err != nil || notes != "updated,other,other" {
		t.Fatalf("updated rows: %q, %v", notes, err)
	}
}

func TestEditExistingColumnAttributes(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT CHECK (body <> ''))")
	w.app.QueueUpdateDraw(func() {
		if err := w.refresh(true); err != nil {
			t.Error(err)
		}
	})
	u.typeRunes("e") // The tree selects notes first.
	u.focusField(t, "表注释")
	u.paste("笔记")
	u.key(tcell.KeyDown)
	u.checkDraftList(t, 0, "1. id  INTEGER", "2. body  TEXT")
	u.key(tcell.KeyEnter)
	u.sync(t)
	if title := w.dialog.frame.GetTitle(); !strings.Contains(title, "修改列定义") {
		t.Fatal(title)
	}
	u.focusField(t, "注释")
	u.paste("编号")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.checkDraftList(t, 0, "1. id  INTEGER  -- 编号", "2. body  TEXT")
	u.key(tcell.KeyDown)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if title := w.dialog.frame.GetTitle(); !strings.Contains(title, "仅列名和注释") {
		t.Fatal(title)
	}
	u.focusField(t, "注释")
	u.paste("正文")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.checkDraftList(t, 1, "1. id  INTEGER  -- 编号", "2. body  TEXT  -- 正文")
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyEnter)
	u.applyPreview(t)
	if w.dialog != nil {
		t.Fatal(w.dialog.status.GetText(false))
	}
	def, err := w.schemaEditor().TableDef("notes")
	if err != nil || def.Comment != "笔记" || def.Columns[0].Comment != "编号" || !def.Columns[0].Primary || def.Columns[1].Comment != "正文" {
		t.Fatalf("%+v %v", def, err)
	}
	if text := w.tree.GetCurrentNode().GetText(); !strings.Contains(text, "body  TEXT  -- 正文") {
		t.Fatal(text)
	}
	if _, err := sqlConn(w).ExecContext(context.Background(), "INSERT INTO notes(body) VALUES ('')"); err == nil {
		t.Fatal("CHECK constraint was lost")
	}
}

func TestDropExistingColumn(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT, tag TEXT); INSERT INTO notes VALUES (1, 'a', 'b')")
	w.app.QueueUpdateDraw(func() {
		if err := w.refresh(true); err != nil {
			t.Error(err)
		}
	})
	u.typeRunes("e")
	u.key(tcell.KeyDown)
	u.key(tcell.KeyDown)
	u.key(tcell.KeyDelete)
	u.checkDraftList(t, 1, "1. id  INTEGER", "2. [删除] body  TEXT", "3. tag  TEXT")
	if hint := w.dialog.status.GetText(false); !strings.Contains(hint, "Del 取消删除") {
		t.Fatal(hint)
	}
	u.key(tcell.KeyEnter)
	u.sync(t)
	if hint := w.dialog.status.GetText(false); !strings.Contains(hint, "已标记删除") {
		t.Fatal(hint)
	}
	// Toggle off and on again.
	u.key(tcell.KeyDelete)
	u.checkDraftList(t, 1, "1. id  INTEGER", "2. body  TEXT", "3. tag  TEXT")
	u.key(tcell.KeyDelete)
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyEnter)
	u.sync(t)
	var preview strings.Builder
	for y := range 24 {
		preview.WriteString(u.row(y) + "\n")
	}
	if !strings.Contains(preview.String(), `DROP COLUMN "body";`) {
		t.Fatal(preview.String())
	}
	u.applyPreview(t)
	if w.dialog != nil {
		t.Fatal(w.dialog.status.GetText(false))
	}
	cols, err := w.conn.Columns("notes")
	if err != nil || len(cols) != 2 || cols[1].Name != "tag" {
		t.Fatal(cols, err)
	}
}
