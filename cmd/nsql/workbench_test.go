package main

import (
	"nvim_sql/internal/db"

	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// Drive the same application event loop used by the terminal, including paste
// framing, mouse hit testing, focus delegation and redraws.
type terminalTest struct {
	t        *testing.T
	w        *workbench
	screen   tcell.SimulationScreen
	rendered chan struct{}
}

func newTerminalTest(t *testing.T) *terminalTest {
	t.Helper()
	conn := ddlTestConn(t)
	var path string
	if err := conn.QueryRowContext(context.Background(), "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(filepath.Dir(path), "demo.nsql")
	if err := os.WriteFile(file, []byte("driver: sqlite\npath: ddl.db\npage_size: 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "CREATE TABLE users(name TEXT); INSERT INTO users VALUES ('Ada'),('Grace'),('Lin')"); err != nil {
		t.Fatal(err)
	}
	w := newWorkbench(conn, file, cfg)
	if err := w.refresh(true); err != nil {
		t.Fatal(err)
	}
	ui := &terminalTest{t: t, w: w, screen: tcell.NewSimulationScreen("UTF-8"), rendered: make(chan struct{}, 1)}
	w.app.SetScreen(ui.screen)
	ui.screen.SetSize(80, 24)
	w.app.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyF12 {
			ui.rendered <- struct{}{}
			return nil
		}
		return w.key(e)
	})
	done := make(chan error, 1)
	go func() { done <- w.run() }()
	t.Cleanup(func() {
		w.app.Stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
		w.result.close()
	})
	ui.sync(t)
	return ui
}

func (u *terminalTest) sync(t *testing.T) {
	t.Helper()
	u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyF12, 0, 0))
	select {
	case <-u.rendered:
		// Wait until the draw following the marker has completed.
		for deadline := time.Now().Add(5 * time.Second); ; {
			var idle bool
			u.w.app.QueueUpdate(func() { idle = u.w.active == nil })
			if idle {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("operation did not finish")
			}
			time.Sleep(time.Millisecond)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("terminal event loop did not respond")
	}
}

func (u *terminalTest) key(k tcell.Key) {
	u.sync(u.t)
	u.w.app.QueueEvent(tcell.NewEventKey(k, 0, tcell.ModNone))
}

func (u *terminalTest) typeRunes(s string) {
	for _, r := range s {
		u.sync(u.t)
		u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
	}
}

func (u *terminalTest) paste(text string) {
	u.sync(u.t)
	u.w.app.QueueEvent(tcell.NewEventPaste(true))
	for _, r := range text {
		if r == '\n' {
			u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		} else {
			u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
		}
	}
	u.w.app.QueueEvent(tcell.NewEventPaste(false))
}

func (u *terminalTest) click(x, y int) {
	u.sync(u.t)
	u.w.app.QueueEvent(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
	u.w.app.QueueEvent(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
}

func (u *terminalTest) row(y int) string {
	var line strings.Builder
	width, _ := u.screen.Size()
	for x := 0; x < width; {
		r, _, _, size := u.screen.GetContent(x, y)
		line.WriteRune(r)
		x += max(1, size)
	}
	return line.String()
}

func TestWorkbenchEditorAndMouse(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	if !strings.Contains(u.row(0), "SQLite") || !strings.HasSuffix(strings.TrimSpace(u.row(0)), "ddl.db") || !strings.Contains(u.row(1), "结构") || !strings.Contains(u.row(1), "执行") || !strings.Contains(u.row(8), "结果") {
		t.Fatal(u.row(0), u.row(1), u.row(8))
	}
	u.click(23, 2)
	const selectSQL = "SELECT 'a;b' AS answer, 2 AS n; -- ;"
	const draft = "INSERT INTO users VALUES ('extra');\n" + selectSQL
	u.paste(draft)
	u.key(tcell.KeyF5)
	u.sync(t)
	if !w.input.HasFocus() || !w.picking || !strings.Contains(u.row(23), "↑↓ 选择  Enter/F5 执行  Esc 取消") {
		t.Fatal(w.panel, u.row(23), w.table.GetCell(0, 0).Text)
	}
	var n int
	if err := sqlConn(w).QueryRowContext(context.Background(), "SELECT count(*) FROM users").Scan(&n); err != nil || n != 3 {
		t.Fatalf("multi-statement draft changed database: %d %v", n, err)
	}
	u.key(tcell.KeyEsc)
	u.sync(t)
	if w.picking || !w.input.HasFocus() {
		t.Fatal("Esc did not cancel picking")
	}

	u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyHome, 0, tcell.ModShift))
	u.click(74, 1)
	u.sync(t)
	selected, _, _ := w.input.GetSelection()
	if selected != selectSQL || w.input.GetText() != draft || !w.input.HasFocus() || w.table.GetCell(1, 1).Text != "a;b" {
		t.Fatalf("run selection: %q, %q, %q", selected, w.input.GetText(), w.table.GetCell(1, 1).Text)
	}
	_, top, _, _ := w.table.GetInnerRect()
	if divider := u.row(top + 2); !strings.Contains(divider, "─┼─") {
		t.Fatalf("missing grid between result columns and rows: %s", divider)
	}

	u.click(3, 3) // Expand users via its marker.
	u.sync(t)
	if !strings.Contains(u.row(4), "name") || !strings.Contains(u.row(23), "n 建表") {
		t.Fatal(u.row(4), u.row(23))
	}
	u.w.app.QueueEvent(tcell.NewEventMouse(5, 4, tcell.WheelDown, tcell.ModNone))
	u.sync(t)
	if col, ok := w.tree.GetCurrentNode().GetReference().(columnNode); !ok || col.column.Name != "name" {
		t.Fatal("wheel did not move to the next column")
	}
	u.click(7, 3)
	u.click(7, 3)
	u.key(tcell.KeyPgDn)
	u.sync(t)
	selected, _, _ = w.input.GetSelection()
	if !w.table.HasFocus() || w.source != "预览 · users" || w.table.GetCell(1, 1).Text != "Grace" || selected != selectSQL {
		t.Fatal(w.source, w.pageInfo, w.panel, selected)
	}
	u.key(tcell.KeyPgUp)
	u.sync(t)
	if w.table.GetCell(1, 1).Text != "Ada" {
		t.Fatal(w.pageInfo)
	}
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyCtrlL)
	u.paste("SELECT name FROM users WHERE 0")
	u.key(tcell.KeyF5)
	u.sync(t)
	if !strings.Contains(u.row(8), "0 行") || w.table.GetRowCount() != 1 || w.table.GetCell(0, 0).Text != "行号" || w.table.GetCell(0, 1).Text != "name" {
		t.Fatal(u.row(8), u.row(9))
	}
	u.screen.SetSize(56, 15)
	u.w.app.QueueEvent(tcell.NewEventResize(56, 15))
	u.typeRunes("o") // q is plain text in insert mode.
	u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone))
	u.sync(t)
	if text := w.input.GetText(); text != "SELECT name FROM users WHERE 0\nq" || w.panel != sqlPanel {
		t.Fatal(text, w.panel)
	}
}

func TestPreviewAndQueryRowNumbers(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE VIEW names AS SELECT name FROM users")
	var refreshErr error
	w.app.QueueUpdateDraw(func() {
		w.cfg.PageSize = 2
		refreshErr = w.refresh(true)
		if refreshErr == nil {
			tables := w.tree.GetRoot().GetChildren()[0]
			w.tree.SetCurrentNode(tables.GetChildren()[0])
		}
	})
	if refreshErr != nil {
		t.Fatal(refreshErr)
	}
	checkPage := func(want ...string) {
		t.Helper()
		u.sync(t)
		var got []string
		for row := 0; row < w.table.GetRowCount(); row++ {
			got = append(got, w.table.GetCell(row, 0).Text)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: row numbers %v, want %v", w.source, got, want)
		}
	}
	checkPaging := func(source string) {
		t.Helper()
		checkPage("行号", "1", "2")
		if w.source != source {
			t.Fatalf("source %q, want %q", w.source, source)
		}
		u.key(tcell.KeyPgDn)
		checkPage("行号", "3")
		u.key(tcell.KeyPgUp)
		checkPage("行号", "1", "2")
	}
	u.key(tcell.KeyEnter) // Preview users.
	checkPaging("预览 · users")
	w.app.QueueUpdateDraw(func() {
		views := w.tree.GetRoot().GetChildren()[1]
		w.tree.SetCurrentNode(views.GetChildren()[0])
		w.focus(treePanel)
	})
	u.key(tcell.KeyEnter) // Preview the view.
	checkPaging("预览 · names")
	u.key(tcell.KeyBacktab)
	u.paste("SELECT name FROM users ORDER BY rowid DESC")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	checkPaging("查询结果")
}

func TestResultRowNumbersWhileScrolling(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	execRowsSQL(t, sqlConn(w), "CREATE TABLE wide(id INTEGER PRIMARY KEY, padding TEXT, label TEXT); INSERT INTO wide VALUES(10, printf('%080d', 1), 'end'), (20, '', 'next')")
	w.app.QueueUpdate(func() { w.cfg.PageSize = 2 })
	u.key(tcell.KeyTab)
	u.paste("SELECT id, padding, label FROM wide ORDER BY id")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyTab)
	u.typeRunes("0h")
	u.editCell("11")
	u.typeRunes("$")
	u.sync(t)
	_, offset := w.table.GetOffset()
	x, y, width := w.table.GetCell(1, 0).GetLastPosition()
	r, _, _, _ := u.screen.GetContent(x+width-1, y)
	if offset == 0 || r != '1' || !strings.Contains(u.row(y), "end") {
		t.Fatalf("scrolled result (offset %d): %s", offset, u.row(y))
	}
	// Click the last field of row two, then the row number of row one.
	// Editing must still target the clicked field, even after scrolling.
	lastX, lastY, _ := w.table.GetCell(2, 3).GetLastPosition()
	u.click(lastX, lastY)
	u.click(x, y)
	u.editCell("updated")
	u.sync(t)
	if w.result.cellValue(0, 0) != "11" || w.result.cellValue(1, 2) != "updated" {
		t.Fatal("first or last field edited on the wrong row or column", w.result.edit.Changes)
	}
}

func TestWorkbenchModalNavigation(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	u.paste("unfinished draft")
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyPgDn)
	u.key(tcell.KeyF2)
	u.sync(t)
	x, y, width, height := w.dialog.frame.GetRect()
	if 2*x+width != 80 || 2*y+height != 24 {
		t.Fatal(x, y, width, height)
	}
	for row := y + 1; row < y+height-1; row++ {
		for _, col := range []int{x + 1, x + width - 2} {
			if r, _, _, _ := u.screen.GetContent(col, row); r != ' ' {
				t.Fatalf("dialog padding at (%d, %d) contains %q", col, row, r)
			}
		}
	}
	u.click(5, 3) // Background tree cannot take focus.
	u.key(tcell.KeyCtrlU)
	u.paste("0")
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.dialog == nil || !strings.Contains(w.dialog.status.GetText(false), "正整数") {
		t.Fatal("missing validation inside settings")
	}
	u.key(tcell.KeyEsc)
	u.sync(t)
	if !w.table.HasFocus() || w.start != 1 || w.table.GetCell(1, 1).Text != "Grace" || w.cfg.PageSize != 1 {
		t.Fatal(w.start, w.panel)
	}
	// At 80×24 the dialog's left padding covers the tree's right border.
	if r, _, _, _ := u.screen.GetContent(x+1, y+1); r != tview.Borders.Vertical {
		t.Fatalf("tree border after Esc = %q", r)
	}
	u.key(tcell.KeyF2)
	u.key(tcell.KeyCtrlU)
	u.paste("2")
	u.key(tcell.KeyEnter)
	u.sync(t)
	cfg, _, err := readConfig(w.configFile)
	if err != nil || cfg.PageSize != 2 || w.start != 0 || !w.table.HasFocus() {
		t.Fatal(cfg, err)
	}
	u.click(7, 3)
	u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'e', tcell.ModNone))
	u.sync(t)
	field, ok := w.app.GetFocus().(*tview.InputField)
	if !ok || field.GetText() != "users" || field.GetLabel() != "表名" {
		t.Fatal("expected the table name on opening the edit dialog")
	}
	u.key(tcell.KeyCtrlU)
	u.paste("people")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.dialog == nil || !strings.Contains(w.dialog.frame.GetTitle(), "SQL 预览") {
		t.Fatal("missing DDL preview")
	}
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyEnter) // Preview again with the same form and focus.
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.sync(t)
	node := w.tree.GetCurrentNode().GetReference()
	if w.dialog != nil || !w.tree.HasFocus() || node != (db.Relation{Name: "people", Kind: "table"}) || w.input.GetText() != "unfinished draft" {
		t.Fatal(w.dialog, w.panel, node)
	}
}

func TestFocusHighlight(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	checkBorder := func(p tview.Primitive, active bool) {
		t.Helper()
		x, y, _, _ := p.GetRect()
		corner, _, style, _ := u.screen.GetContent(x, y)
		fg, _, attr := style.Decompose()
		if active {
			if corner != '╔' || fg != focusColor || attr&tcell.AttrBold == 0 {
				t.Fatalf("missing focus border at (%d,%d): %c %v", x, y, corner, style)
			}
		} else if corner != '┌' || fg == focusColor {
			t.Fatalf("inactive border at (%d,%d): %c %v", x, y, corner, style)
		}
	}
	checkControl := func() {
		t.Helper()
		u.sync(t)
		p := w.app.GetFocus()
		x, y, width, height := p.GetRect()
		for row := y; row < y+height; row++ {
			for col := x; col < x+width; col++ {
				_, _, style, _ := u.screen.GetContent(col, row)
				if style == focusedControl {
					return
				}
			}
		}
		t.Fatalf("%T at (%d,%d) has no visible focus highlight", p, x, y)
	}
	for _, p := range []tview.Primitive{w.tree, w.input, w.table, w.historyTable} {
		checkBorder(p, true)
		u.key(tcell.KeyTab)
		u.sync(t)
		checkBorder(p, false)
	}
	u.key(tcell.KeyF2)
	checkControl() // Page size.
	checkBorder(w.tree, false)
	u.key(tcell.KeyEsc)
	u.typeRunes("n")
	checkControl() // Table name.
	u.key(tcell.KeyDown)
	u.checkDraftList(t, 0)
	checkBorder(w.app.GetFocus(), true)
	u.typeRunes("n")
	checkControl() // Column name.
	u.key(tcell.KeyTab)
	checkControl() // Type.
	u.key(tcell.KeyEnter)
	checkControl() // Open type menu.
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyTab)
	checkControl() // PRIMARY KEY checkbox.
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyBacktab)
	checkControl() // SQL preview button.
}

func TestCreateTableDialogLayers(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.w.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'n', tcell.ModNone))
	u.paste("notes")
	u.key(tcell.KeyDown)
	u.checkDraftList(t, 0)
	u.typeRunes("n")
	u.paste("body")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter) // Open the type menu, then cancel only the menu.
	u.key(tcell.KeyEsc)
	u.sync(t)
	if w.dialog == nil || !strings.Contains(w.dialog.frame.GetTitle(), "列定义") || w.dialog.menuOpen() {
		t.Fatal("Esc left the column form with the type menu open")
	}
	u.key(tcell.KeyEsc)
	u.checkDraftList(t, 0)
	u.typeRunes("n")
	u.paste("body")
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyLeft)
	u.key(tcell.KeyEnter) // Save column.
	u.sync(t)
	list, ok := w.app.GetFocus().(*tview.List)
	if !ok || list.GetItemCount() != 1 || w.dialog == nil || !strings.Contains(w.dialog.frame.GetTitle(), "新建表") {
		t.Fatal("saving the column did not return to the draft list")
	}
	u.key(tcell.KeyBacktab) // Preview SQL from the last form button.
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.dialog != nil || w.tree.GetCurrentNode().GetReference() != (db.Relation{Name: "notes", Kind: "table"}) {
		t.Fatal("new table was not selected after apply")
	}
	cols, err := w.conn.Columns("notes")
	if err != nil || len(cols) != 1 || cols[0] != (db.Column{Name: "body", Decl: "TEXT"}) {
		t.Fatal(cols, err)
	}
}

func (u *terminalTest) checkDraftList(t *testing.T, selected int, rows ...string) {
	t.Helper()
	u.sync(t)
	list, ok := u.w.app.GetFocus().(*tview.List)
	if !ok {
		t.Fatalf("expected focus on draft list, got %T", u.w.app.GetFocus())
	}
	if n := list.GetItemCount(); n != len(rows) || list.GetCurrentItem() != selected {
		t.Fatalf("list has %d rows, selected %d; want %d rows, selected %d", n, list.GetCurrentItem(), len(rows), selected)
	}
	for i, want := range rows {
		if got, _ := list.GetItemText(i); got != want {
			t.Errorf("row %d = %q, want %q", i+1, got, want)
		}
	}
}

func TestDraftListAddColumn(t *testing.T) {
	u := newTerminalTest(t)
	u.typeRunes("n") // Open the dialog and type shortcut letters into the table name.
	u.typeRunes("nm")
	u.sync(t)
	field, ok := u.w.app.GetFocus().(*tview.InputField)
	if !ok || field.GetText() != "nm" {
		t.Fatal("table name did not receive typed letters")
	}
	u.key(tcell.KeyUp)
	u.checkDraftList(t, 0)
	returnToName := func() {
		t.Helper()
		u.key(tcell.KeyUp)
		u.sync(t)
		name, ok := u.w.app.GetFocus().(*tview.InputField)
		if !ok || name.GetLabel() != "表名" || name.GetText() != "nm" {
			t.Fatal("Up at the top of the draft list should focus the existing table name")
		}
		u.key(tcell.KeyDown)
	}
	returnToName()
	u.checkDraftList(t, 0)
	u.key(tcell.KeyDelete)
	u.typeRunes("m") // An empty list stays ready for n.
	saveNew := func(name string) {
		u.typeRunes("n")
		u.typeRunes(name)
		u.key(tcell.KeyBacktab)
		u.key(tcell.KeyLeft)
		u.key(tcell.KeyEnter)
	}
	saveNew("mn")
	u.checkDraftList(t, 0, "1. mn  TEXT")
	u.typeRunes("m")
	u.key(tcell.KeyDelete)
	u.checkDraftList(t, 0)
	saveNew("first")
	saveNew("second")
	u.checkDraftList(t, 1, "1. first  TEXT", "2. second  TEXT")
	u.key(tcell.KeyUp)
	u.checkDraftList(t, 0, "1. first  TEXT", "2. second  TEXT")
	returnToName()
	u.checkDraftList(t, 0, "1. first  TEXT", "2. second  TEXT")
	u.typeRunes("nunsaved")
	u.key(tcell.KeyEsc)
	u.checkDraftList(t, 0, "1. first  TEXT", "2. second  TEXT")
	saveNew("last")
	u.checkDraftList(t, 2, "1. first  TEXT", "2. second  TEXT", "3. last  TEXT")
}

func TestDraftListMoveColumn(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	w.app.QueueUpdateDraw(func() {
		editor := schemaEditor{w: w, table: "items", cols: []db.ColumnDef{
			{Name: "id", Decl: "INTEGER", Primary: true},
			{Name: "label", Decl: "TEXT", NotNull: true, Unique: true, DefaultKind: db.TextDefault, Value: "sample"},
			{Name: "price", Decl: "DECIMAL(8,2)", DefaultKind: db.NumberDefault, Value: "1.25"},
		}}
		editor.tableForm(false)
	})
	u.key(tcell.KeyBacktab)
	u.typeRunes("m")
	u.key(tcell.KeyUp) // First row stays first.
	u.checkDraftList(t, 0, "1. id  INTEGER", "2. label  TEXT", "3. price  DECIMAL(8,2)")
	if got := w.dialog.status.GetText(false); got != "↑↓ 移动　Enter 确认　Esc 取消" {
		t.Fatal(got)
	}
	u.key(tcell.KeyDown)
	u.checkDraftList(t, 1, "1. label  TEXT", "2. id  INTEGER", "3. price  DECIMAL(8,2)")
	u.key(tcell.KeyDown)
	u.key(tcell.KeyDown) // Last row stays last.
	u.key(tcell.KeyTab)
	u.click(12, 4) // The table name cannot take focus during a move.
	u.checkDraftList(t, 2, "1. label  TEXT", "2. price  DECIMAL(8,2)", "3. id  INTEGER")
	u.key(tcell.KeyEnter)
	u.checkDraftList(t, 2, "1. label  TEXT", "2. price  DECIMAL(8,2)", "3. id  INTEGER")
	u.typeRunes("m")
	u.key(tcell.KeyUp)
	u.key(tcell.KeyUp)
	u.checkDraftList(t, 0, "1. id  INTEGER", "2. label  TEXT", "3. price  DECIMAL(8,2)")
	u.key(tcell.KeyEsc)
	u.checkDraftList(t, 2, "1. label  TEXT", "2. price  DECIMAL(8,2)", "3. id  INTEGER")

	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyEnter)
	u.sync(t)
	var screen strings.Builder
	_, height := u.screen.Size()
	for y := 0; y < height; y++ {
		screen.WriteString(u.row(y) + "\n")
	}
	preview := screen.String()
	for _, line := range []string{
		`CREATE TABLE main."items" (`,
		`"label" TEXT NOT NULL UNIQUE DEFAULT 'sample',`,
		`"price" "DECIMAL(8,2)" DEFAULT 1.25,`,
		`"id" INTEGER PRIMARY KEY`,
	} {
		_, after, found := strings.Cut(preview, line)
		if !found {
			t.Fatalf("missing or out of order in preview: %s\n%s", line, screen.String())
		}
		preview = after
	}
	u.key(tcell.KeyRight)
	u.key(tcell.KeyEnter)
	u.sync(t)
	cols, err := w.conn.Columns("items")
	if err != nil || !slices.Equal(cols, []db.Column{{Name: "label", Decl: "TEXT"}, {Name: "price", Decl: "DECIMAL(8,2)"}, {Name: "id", Decl: "INTEGER"}}) {
		t.Fatal(cols, err)
	}
	ctx := context.Background()
	var label string
	var price float64
	var id int
	if err := sqlConn(w).QueryRowContext(ctx, "INSERT INTO items DEFAULT VALUES RETURNING *").Scan(&label, &price, &id); err != nil || label != "sample" || price != 1.25 || id != 1 {
		t.Fatalf("inserted row = (%q, %v, %d), err = %v", label, price, id, err)
	}
	for _, sql := range []string{
		"INSERT INTO items(label) VALUES (NULL)",
		"INSERT INTO items(label) VALUES ('sample')",
		"INSERT INTO items(id, label) VALUES (1, 'other')",
	} {
		if _, err := sqlConn(w).ExecContext(ctx, sql); err == nil {
			t.Errorf("missing constraint: %s", sql)
		}
	}
}

func TestEditTableDraftDialog(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyRight)
	u.key(tcell.KeyDown)
	u.typeRunes("e")
	u.checkDraftList(t, 0, "1. name  TEXT")
	if !strings.Contains(w.dialog.frame.GetTitle(), "修改表") {
		t.Fatal(w.dialog.frame.GetTitle())
	}
	if hint := w.dialog.status.GetText(false); !strings.Contains(hint, "Enter 修改  Del 删除") || strings.Contains(hint, "移动") {
		t.Fatal(hint)
	}
	// Existing columns cannot move; Del toggles the drop mark.
	u.typeRunes("m")
	u.key(tcell.KeyDelete)
	u.key(tcell.KeyDelete)
	u.checkDraftList(t, 0, "1. name  TEXT")
	u.key(tcell.KeyUp)
	u.sync(t)
	field, ok := w.app.GetFocus().(*tview.InputField)
	if !ok || field.GetText() != "users" {
		t.Fatal("first row did not return to table name")
	}
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if got := w.dialog.status.GetText(false); got != "没有待应用的修改" {
		t.Fatal(got)
	}
	u.key(tcell.KeyDown)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyCtrlU)
	u.paste("discarded")
	u.key(tcell.KeyEsc)
	u.checkDraftList(t, 0, "1. name  TEXT")
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyCtrlU)
	u.paste("label")
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyLeft)
	u.key(tcell.KeyEnter)
	u.checkDraftList(t, 0, "1. label  TEXT")
	save := func() {
		u.key(tcell.KeyBacktab)
		u.key(tcell.KeyLeft)
		u.key(tcell.KeyEnter)
	}
	u.typeRunes("nfirst")
	save()
	u.checkDraftList(t, 1, "1. label  TEXT", "2. first  TEXT")
	if hint := w.dialog.status.GetText(false); !strings.Contains(hint, "Del 删除") || strings.Contains(hint, "m 移动") {
		t.Fatal(hint)
	}
	u.typeRunes("nsecond")
	save()
	u.checkDraftList(t, 2, "1. label  TEXT", "2. first  TEXT", "3. second  TEXT")
	if hint := w.dialog.status.GetText(false); !strings.Contains(hint, "m 移动") {
		t.Fatal(hint)
	}
	u.typeRunes("m")
	u.key(tcell.KeyUp)
	u.key(tcell.KeyUp)
	u.key(tcell.KeyEnter)
	u.checkDraftList(t, 1, "1. label  TEXT", "2. second  TEXT", "3. first  TEXT")
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyEnter)
	u.key(tcell.KeyCtrlU)
	u.paste("note")
	save()
	u.checkDraftList(t, 1, "1. label  TEXT", "2. note  TEXT", "3. first  TEXT")
	u.key(tcell.KeyDown)
	u.key(tcell.KeyDelete)
	u.checkDraftList(t, 1, "1. label  TEXT", "2. note  TEXT")
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyEnter)
	u.sync(t)
	var preview strings.Builder
	for y := 0; y < 24; y++ {
		preview.WriteString(u.row(y) + "\n")
	}
	if !strings.Contains(preview.String(), `RENAME COLUMN "name" TO "label";`) || !strings.Contains(preview.String(), `ADD COLUMN "note" TEXT;`) {
		t.Fatal(preview.String())
	}
	u.key(tcell.KeyEsc)
	u.key(tcell.KeyDown)
	u.checkDraftList(t, 1, "1. label  TEXT", "2. note  TEXT")
	u.key(tcell.KeyEsc)
	u.sync(t)
	node := w.tree.GetCurrentNode().GetReference()
	if w.dialog != nil || !w.tree.HasFocus() || node != (columnNode{db.Relation{Name: "users", Kind: "table"}, db.Column{Name: "name", Decl: "TEXT"}}) {
		t.Fatal(node)
	}
	cols, err := w.conn.Columns("users")
	if err != nil || !slices.Equal(cols, []db.Column{{Name: "name", Decl: "TEXT"}}) {
		t.Fatal(cols, err)
	}
}

func TestEditTableApplyRetry(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	if _, err := sqlConn(w).ExecContext(context.Background(), "CREATE TABLE taken(id)"); err != nil {
		t.Fatal(err)
	}
	u.typeRunes("e")
	u.key(tcell.KeyCtrlU)
	u.paste("taken")
	u.key(tcell.KeyDown)
	u.typeRunes("nnote")
	u.key(tcell.KeyBacktab)
	u.key(tcell.KeyLeft)
	u.key(tcell.KeyEnter)
	apply := func() {
		u.key(tcell.KeyEnter)
		u.key(tcell.KeyRight)
		u.key(tcell.KeyEnter)
		u.sync(t)
	}
	u.key(tcell.KeyBacktab)
	apply()
	if w.dialog == nil || !strings.Contains(w.dialog.status.GetText(false), "taken") || !strings.Contains(w.dialog.frame.GetTitle(), "修改表") {
		t.Fatal("expected SQLite error in draft")
	}
	cols, err := w.conn.Columns("users")
	if err != nil || !slices.Equal(cols, []db.Column{{Name: "name", Decl: "TEXT"}}) {
		t.Fatal(cols, err)
	}
	u.key(tcell.KeyDown)
	u.checkDraftList(t, 1, "1. name  TEXT", "2. note  TEXT")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyCtrlU)
	u.paste("people")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)
	apply()
	if got := w.tree.GetCurrentNode().GetReference(); w.dialog != nil || got != (columnNode{db.Relation{Name: "people", Kind: "table"}, db.Column{Name: "note", Decl: "TEXT"}}) {
		t.Fatal(got)
	}
	u.typeRunes("e")
	u.checkDraftList(t, 1, "1. name  TEXT", "2. note  TEXT")
	u.key(tcell.KeyEsc)
}

func TestExecutionHistory(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	if !strings.Contains(u.row(15), "历史") || w.historyTable.GetCell(0, 0).Text != "暂无执行记录" {
		t.Fatal(u.row(15), w.historyTable.GetCell(0, 0).Text)
	}
	u.key(tcell.KeyEnter) // Preview users.
	u.key(tcell.KeyBacktab)
	u.paste("SELECT\n  1")
	u.key(tcell.KeyF5)
	u.key(tcell.KeyCtrlL)
	u.paste("SELECT nope FROM users")
	u.key(tcell.KeyF5)
	u.sync(t)
	want := []string{"SELECT nope FROM users", "SELECT 1", `SELECT * FROM main."users" LIMIT 1 OFFSET 0`}
	if len(w.history) != 3 || w.historyTable.GetRowCount() != 4 {
		t.Fatal(len(w.history), w.historyTable.GetRowCount())
	}
	for i, q := range want {
		wantText := coloredSQL(sqliteDialect{}, q)
		if i == 0 { // The failed entry is not colored.
			wantText = tview.Escape(q)
		}
		if text := w.historyTable.GetCell(i+1, 2).Text; text != wantText {
			t.Fatalf("row %d = %q, want %q", i+1, text, q)
		}
	}
	if w.historyTable.GetCell(1, 0).Color != tcell.ColorRed || w.historyTable.GetCell(2, 0).Color == tcell.ColorRed {
		t.Fatal("failed entry is not highlighted")
	}
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab)
	u.sync(t)
	if !w.historyTable.HasFocus() || !strings.Contains(u.row(23), "填入 SQL 区") {
		t.Fatal(w.panel, u.row(23))
	}
	u.key(tcell.KeyDown)
	u.key(tcell.KeyEnter)
	u.sync(t)
	if !w.input.HasFocus() || w.input.GetText() != "SELECT\n  1" || len(w.history) != 3 {
		t.Fatal(w.panel, w.input.GetText())
	}
}

func TestExecuteSelectedStatementsStopsOnError(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const first = "INSERT INTO users VALUES ('first');"
	const second = "SELECT no_such_column;"
	const draft = first + "\n" + second + "\nINSERT INTO users VALUES ('skipped');"
	w.app.QueueUpdateDraw(func() {
		w.input.SetText(draft, false)
		w.input.Select(0, len(draft))
	})
	u.key(tcell.KeyF5)
	u.sync(t)
	if w.picking || !w.input.HasSelection() {
		t.Fatal("selected statements did not run directly with the selection preserved")
	}
	checkEditorMark(t, u, 0, '✓', tcell.ColorGreen)
	checkEditorMark(t, u, 1, '✗', tcell.ColorRed)
	checkEditorMark(t, u, 2, ' ', tcell.ColorDefault)
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM users WHERE name='first'", "1")
	checkScalar(t, sqlConn(w), "SELECT count(*) FROM users WHERE name='skipped'", "0")
	if len(w.history) != 2 || w.history[0].query != first || w.history[0].failed || w.history[1].query != second || !w.history[1].failed {
		t.Fatalf("unexpected history: %+v", w.history)
	}
	if got := w.table.GetCell(0, 0).Text; !strings.Contains(got, "第 2 条语句执行失败") || !strings.Contains(got, "no_such_column") {
		t.Fatalf("result error = %q", got)
	}
}

func TestExecuteSelectedStatementsShowsLastResult(t *testing.T) {
	u := newTerminalTest(t)
	w := u.w
	u.key(tcell.KeyTab)
	const draft = "SELECT 7 AS discarded;\nSELECT name AS answer FROM users ORDER BY name;"
	w.app.QueueUpdateDraw(func() {
		w.input.SetText(draft, false)
		w.input.Select(0, len(draft))
	})
	u.click(74, 1) // Execute from the editor title bar.
	u.sync(t)
	if w.source != "查询结果" || w.table.GetCell(0, 1).Text != "answer" || w.table.GetCell(1, 1).Text != "Ada" {
		t.Fatal(w.source, w.table.GetCell(0, 1).Text, w.table.GetCell(1, 1).Text)
	}
	u.key(tcell.KeyTab)
	u.key(tcell.KeyPgDn)
	u.sync(t)
	if got := w.table.GetCell(1, 1).Text; got != "Grace" {
		t.Fatalf("last query next page = %q, want Grace", got)
	}
}

func TestMySQLExecuteSelectedStatements(t *testing.T) {
	conn, _ := mysqlTestConn(t)
	w := newTestWorkbench(conn, "", config{PageSize: 1})
	t.Cleanup(func() { w.result.close() })
	const draft = "SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3;\nSELECT 42 AS answer;"
	w.input.SetText(draft, false)
	w.input.Select(0, len(draft))
	w.executeDraft()
	if len(w.history) != 2 || w.history[0].failed || w.history[1].failed || w.table.GetCell(1, 1).Text != "42" {
		t.Fatal(w.history, w.table.GetCell(0, 0).Text, w.table.GetCell(1, 1).Text)
	}
}
