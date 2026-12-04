package main

import (
	"context"
	"errors"
	"github.com/gdamore/tcell/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCancelSlowSQLInTerminal(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const slow = "WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n;"
	const draft = "SELECT 1;\n" + slow + "\nINSERT INTO users VALUES ('skipped');"
	w.app.QueueUpdateDraw(func() {
		w.input.SetText(draft, false)
		w.input.Select(0, len(draft))
	})
	press := func(key tcell.Key) { w.app.QueueEvent(tcell.NewEventKey(key, 0, 0)) }
	press(tcell.KeyF5)
	for _, want := range []string{"SQL 执行中 · 0 秒", "SQL 执行中 · 1 秒"} {
		deadline := time.Now().Add(4 * time.Second)
		for {
			var got string
			w.app.QueueUpdate(func() { got = w.footer.GetText(false) })
			if strings.Contains(got, want) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("wanted %q, got %q", want, got)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	press(tcell.KeyF5)
	press(tcell.KeyCtrlC)
	press(tcell.KeyCtrlC)
	u.sync(t)
	if got := w.table.GetCell(0, 0).Text; got != "已终止" || len(w.history) != 2 || w.history[0].failed || !w.history[1].failed {
		t.Fatal(got, w.history)
	}
	checkEditorMark(t, u, 0, '✓', tcell.ColorGreen)
	checkEditorMark(t, u, 1, '✗', tcell.ColorRed)
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM users WHERE name='skipped'", "0")
	u.key(tcell.KeyCtrlL)
	u.paste("SELECT 1")
	u.key(tcell.KeyF5)
	u.sync(t)
	if got := w.table.GetCell(1, 1).Text; got != "1" {
		t.Fatal(got)
	}
}

func TestCancelNativeSQLiteCursor(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, "CREATE TABLE items(id INTEGER PRIMARY KEY); INSERT INTO items VALUES(1),(2)")
	q := "SELECT id FROM items WHERE id=1 OR (WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n)>0"
	cur, draft, err := c.QueryEditable(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if cur == nil || draft == nil {
		t.Skip("query shape is read-only")
	}
	defer cur.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = cur.Fetch(ctx, func([]any) bool { cancel(); return true })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCancelBatchKeepsDraft(t *testing.T) {
	w, _ := previewFixture(t, 2)
	c := sqlConn(w)
	execRowsSQL(t, c, "CREATE TRIGGER slow BEFORE UPDATE ON items WHEN NEW.id=2 BEGIN SELECT (WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT sum(x) FROM n);END")
	w.previewNode(w.tree.GetCurrentNode())
	d := w.result.edit
	for i := 0; i < 2; i++ {
		if err := d.Set(i, 1, "changed"); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()
	err := c.ApplyRows(ctx, d, d.Batch())
	if !errors.Is(err, context.Canceled) || len(d.Changes) != 2 {
		t.Fatal(err, d.Changes)
	}
	checkScalar(t, c, "SELECT count(*) FROM items WHERE value='changed'", "0")
}

func TestCancelExportFile(t *testing.T) {
	for i, format := range exportFormats {
		t.Run(format.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "output"+format.ext)
			d := testExportData()
			d.rows = make([][]any, 400000)
			row := []any{"payload", int64(42), nil, nil}
			for i := range d.rows {
				d.rows[i] = row
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- exportFile(ctx, path, i, d) }()
			for {
				if _, err := os.Stat(path); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("export ended before cancellation: %v", err)
				case <-time.After(time.Millisecond):
				}
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("partial file: %v", err)
			}
		})
	}
}

func TestCancelAfterCompletion(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	var stale *tcell.EventKey
	w.app.QueueUpdate(func() { w.submit("SELECT 42"); stale = tcell.NewEventKey(tcell.KeyCtrlC, 0, 0) })
	u.sync(t)
	w.app.QueueUpdate(func() {
		w.submit("SELECT 1")
		w.key(stale)
		if w.active.ctx.Err() != nil {
			t.Error("late key cancelled the next operation")
		}
	})
	u.sync(t)
	if len(w.history) != 2 || w.history[0].failed || w.history[1].failed {
		t.Fatal(w.history)
	}
}
