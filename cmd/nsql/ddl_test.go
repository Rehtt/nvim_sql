package main

import (
	"reflect"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestRenameWithActiveCursorInTransaction(t *testing.T) {
	w := newTestWorkbench(ddlTestConn(t), "", config{PageSize: 1})
	defer func() { w.result.close() }()
	w.submit(`CREATE TABLE "select" ("原 ""列" INTEGER)`)
	w.submit(`INSERT INTO "select" VALUES (1),(2),(3)`)
	w.submit(`CREATE TEMP TABLE "select" (other TEXT)`)
	w.submit("BEGIN")
	w.submit(`SELECT * FROM main."select"`)
	w.input.SetText("unfinished SQL", true)
	cursor := w.result
	w.selectObject("select", `原 "列`)
	key := func(k tcell.Key, r rune) {
		if ev := w.key(tcell.NewEventKey(k, r, tcell.ModNone)); ev != nil {
			w.dialog.frame.InputHandler()(ev, func(p tview.Primitive) { w.app.SetFocus(p) })
		}
	}
	for _, apply := range []bool{false, true} {
		key(tcell.KeyRune, 'e')
		key(tcell.KeyEnter, 0)
		f, ok := w.app.GetFocus().(*tview.InputField)
		if !ok || f.GetText() != `原 "列` {
			t.Fatal("expected rename form with raw column name")
		}
		f.SetText("new col")
		key(tcell.KeyBacktab, 0)
		key(tcell.KeyLeft, 0)
		key(tcell.KeyEnter, 0)
		key(tcell.KeyBacktab, 0)
		key(tcell.KeyEnter, 0)
		if w.result != cursor || cursor.rows == nil {
			t.Fatal("preview closed result cursor")
		}
		if !apply {
			key(tcell.KeyEscape, 0)
			key(tcell.KeyEscape, 0)
			if w.result != cursor || cursor.rows == nil {
				t.Fatal("cancel closed result cursor")
			}
			continue
		}
		key(tcell.KeyTab, 0)
		key(tcell.KeyEnter, 0)
	}
	if w.dialog != nil || cursor.rows != nil || w.input.GetText() != "unfinished SQL" {
		t.Fatal("apply did not close preview and cursor or changed SQL draft")
	}
	got := w.tree.GetCurrentNode().GetReference()
	if got != (columnNode{db.Relation{Name: "select", Kind: "table"}, db.Column{Name: "new col", Decl: "INTEGER"}}) {
		t.Fatal(got)
	}
	w.submit(`SELECT * FROM main."select"`)
	if w.result.columns[0] != "new col" || w.result.cellValue(0, 0) != "1" {
		t.Fatal(w.result)
	}
	w.submit("ROLLBACK")
	node := w.tree.GetCurrentNode()
	w.expand(node)
	if got := node.GetChildren()[0].GetReference().(columnNode).column.Name; got != `原 "列` {
		t.Fatal(got)
	}
}

func TestReadOnlyTreeObjects(t *testing.T) {
	w := newTestWorkbench(ddlTestConn(t), "", config{PageSize: 10})
	defer func() { w.result.close() }()
	w.submit("CREATE VIRTUAL TABLE docs USING fts5(note)")
	w.submit("INSERT INTO docs VALUES ('example')")
	w.submit("CREATE VIEW notes AS SELECT note FROM docs")
	for _, group := range w.tree.GetRoot().GetChildren() {
		nodes := group.GetChildren()
		if len(nodes) != 1 {
			t.Fatal("expected one relation in", group.GetText(), nodes)
		}
		node := nodes[0]
		w.expand(node)
		col := node.GetChildren()[0]
		for _, target := range []*tview.TreeNode{node, col} {
			w.tree.SetCurrentNode(target)
			w.key(tcell.NewEventKey(tcell.KeyRune, 'e', tcell.ModNone))
			if w.dialog != nil {
				t.Fatal("unexpected edit form for", target.GetText())
			}
		}
		w.tree.SetCurrentNode(node)
		w.key(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone))
		if !reflect.DeepEqual(resultText(w.result), [][]string{{"example"}}) {
			t.Fatal(resultText(w.result))
		}
		w.focus(0)
	}
}
