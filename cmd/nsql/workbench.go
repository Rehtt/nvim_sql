package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-runewidth"
	"github.com/rivo/tview"

	"github.com/Rehtt/nvim_sql/internal/db"
)

const (
	treePanel = iota
	sqlPanel
	resultPanel
	historyPanel
)

const focusColor = tcell.ColorYellow

// The result table reserves column zero for row numbers.
const firstDataColumn = 1

type resultTable struct {
	*tview.Table
	w *workbench
}

func (t resultTable) Draw(screen tcell.Screen) {
	// Flex 已为本帧分配结果表的矩形，标题可以按实际宽度截断。
	_, _, width, _ := t.GetRect()
	t.w.setResultTitle(width)
	padding := 0
	if len(t.w.results) >= 2 {
		padding = 1
	}
	t.SetBorderPadding(padding, 0, 0, 0)
	t.Table.Draw(screen)
	// tview can fit a partial column to the left of the selection, then
	// expand it on the next draw and push the selected column off screen.
	x, y, width, _ := t.GetInnerRect()
	_, rightmost := t.CellAt(x+width-2, y+1)
	_, selected := t.GetSelection()
	if rightmost >= firstDataColumn && selected > rightmost {
		rowOffset, _ := t.GetOffset()
		t.SetOffset(rowOffset, selected-firstDataColumn)
		t.Table.Draw(screen)
	}
	barX, barY, barWidth := t.w.resultTabBar()
	for i, label := range t.w.resultTabLabels(barWidth) {
		style := tcell.StyleDefault
		if i == t.w.resultIndex {
			style = focusedControl
		}
		if t.w.results[i].message != "" {
			color := tcell.ColorRed
			if i == t.w.resultIndex {
				color = tcell.ColorDarkRed
			}
			style = style.Foreground(color)
		}
		for _, r := range label {
			screen.SetContent(barX, barY, r, nil, style)
			barX += runewidth.RuneWidth(r)
		}
	}
}

var focusedControl = tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(focusColor).Bold(true)

// Open drop-down lists have no border, so give them their own background.
var dropdownList = tcell.StyleDefault.Foreground(tcell.ColorWhite).Background(tcell.PaletteColor(238))

type resultTab struct {
	result  *result
	start   int
	source  string
	message string
}

type workbench struct {
	active                     *operation
	lastOperation              time.Time
	inlineOperations, stopping bool
	conn                       db.Conn
	configFile                 string // Empty when opening a database directly.
	cfg                        config
	app                        *tview.Application
	catalog                    schemaCatalog
	completion                 completionMenu
	tree                       *schemaTree
	historyTable               *tview.Table
	history                    []historyEntry
	historyOffset              int // Display columns cut from the selected statement.
	historyManual              bool
	historyPause               int
	historyTick                int // Identifies the current scroll timer chain.
	historyTimer               *time.Timer
	input                      *tview.TextArea
	table                      *tview.Table
	resultTable                resultTable
	header, footer             *tview.TextView
	layout                     *tview.Flex
	panels, left, right        *tview.Flex
	dialog                     *dialog
	panel                      int
	result                     *result
	results                    []resultTab
	resultIndex                int
	pageRows                   []int
	screen                     tcell.Screen
	selection                  *resultSelection
	vim                        vimState
	pendingKey                 rune
	syntax                     syntaxCache
	lineNumbers                lineNumberCache
	executedStatements         map[string]bool // Identical trimmed statement text shares the latest result.
	picking                    bool
	pickSelected               int
	source, pageInfo           string
	start                      int
	schemaVersion              int64
	flashID                    int // Identifies the latest temporary footer message.
}

// flashDuration is how long a temporary footer message stays before the
// panel hints return. Tests shorten it.
var flashDuration = 5 * time.Second

// flash shows a temporary footer message, such as a copy status. A later
// footer change before the timer fires keeps that newer text.
func (w *workbench) flash(text string) {
	w.footer.SetText(text)
	w.flashID++
	id := w.flashID
	time.AfterFunc(flashDuration, func() {
		w.app.QueueUpdateDraw(func() {
			if id == w.flashID && w.footer.GetText(false) == text {
				w.updatePanels()
			}
		})
	})
}

func init() {
	tview.Styles.PrimitiveBackgroundColor = tcell.ColorDefault
	tview.Styles.PrimaryTextColor = tcell.ColorDefault
	tview.Styles.TitleColor = tcell.ColorDefault
	tview.Styles.BorderColor = tcell.ColorDefault
	tview.Styles.SecondaryTextColor = tcell.ColorDarkRed
}

func newWorkbench(conn db.Conn, configFile string, cfg config) *workbench {
	w := &workbench{
		conn: conn, configFile: configFile, cfg: cfg, app: tview.NewApplication(),
		input:  tview.NewTextArea().SetTextStyle(tcell.StyleDefault).SetSelectedStyle(tcell.StyleDefault.Reverse(true)),
		table:  tview.NewTable().SetFixed(1, 0).SetSelectable(true, true).SetSelectedStyle(tcell.StyleDefault.Reverse(true)),
		header: hintView().SetWrap(false), footer: hintView().SetWrap(false),
		historyTable:       tview.NewTable().SetFixed(1, 0).SetSelectedStyle(tcell.StyleDefault.Reverse(true)),
		source:             "结果",
		executedStatements: make(map[string]bool),
	}
	w.tree = &schemaTree{TreeView: tview.NewTreeView().SetTopLevel(1).SetGraphics(false), w: w}
	for i, box := range []*tview.Box{w.tree.Box, w.input.Box, w.table.Box, w.historyTable.Box} {
		box.SetBorder(true).SetTitleAlign(tview.AlignLeft).SetFocusFunc(func() {
			if w.panel != i {
				w.picking = false
				w.clearSelection()
				w.closeCompletion()
				if i == sqlPanel {
					w.vim = vimState{reg: w.vim.reg, regLines: w.vim.regLines, last: w.vim.last}
				}
			}
			w.panel = i
			w.updatePanels()
			if i == historyPanel {
				w.startHistoryScroll()
			}
		})
	}
	w.configureHistory()
	w.table.SetSelectionChangedFunc(func(_, _ int) {
		if w.selection != nil {
			w.paintSelection()
		}
	})
	w.configureEditor()
	w.resultTable = resultTable{w.table, w}
	w.right = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(w.input, 0, 1, false).AddItem(w.resultTable, 0, 2, false)
	w.left = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(w.tree, 0, 2, false).AddItem(w.historyTable, 0, 1, false)
	w.panels = tview.NewFlex().AddItem(w.left, 0, 1, false).AddItem(w.right, 0, 3, false)
	w.layout = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(w.header, 1, 0, false).AddItem(w.panels, 0, 1, false).AddItem(w.footer, 1, 0, false)
	w.app.EnableMouse(true).EnablePaste(true).SetRoot(w.layout, true).SetInputCapture(w.key)
	w.configureClicks()
	w.app.SetAfterDrawFunc(func(screen tcell.Screen) {
		w.drawLineNumbers(screen)
		w.drawSyntax(screen)
		w.drawStatementPick(screen)
		w.drawCompletion(screen)
		w.updateHistoryScroll(screen)
	})
	path := displayText(cfg.target())
	name := conn.Name()
	w.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		w.screen = screen
		width, height := screen.Size()
		available := max(1, width-runewidth.StringWidth(name)-3)
		label := path
		if n := runewidth.StringWidth(path); n > available {
			label = runewidth.TruncateLeft(path, n-available+1, "…")
		}
		w.header.SetText(" " + name + "  " + label)
		if w.dialog == nil && w.panel == sqlPanel && w.vim.mode == vimInsert {
			screen.SetCursorStyle(tcell.CursorStyleSteadyBar)
		} else {
			screen.SetCursorStyle(tcell.CursorStyleDefault)
		}
		if w.dialog != nil {
			w.layout.SetRect(0, 0, width, height)
			w.layout.Draw(screen)
			w.dialog.center(width, height)
			x, y, _, h := w.dialog.frame.GetRect()
			clearWideBefore(screen, x, y, h)
		}
		return false
	})
	w.drawHistory()
	w.message("在结构树按 Enter 预览，或在 SQL 区按 F5 执行")
	w.focus(treePanel)
	return w
}

func (w *workbench) configureEditor() {
	w.input.SetMovedFunc(w.closeCompletion).SetChangedFunc(func() {
		w.closeCompletion()
		w.stopPick()
	})
	w.input.SetDrawFunc(func(s tcell.Screen, x, y, width, height int) (int, int, int, int) {
		if width >= 16 {
			tview.Print(s, "[::u]执行", x+width-7, y, 4, tview.AlignLeft, tcell.ColorRed)
		}
		width = max(0, width-2)
		gutter := w.lineNumberWidth(width)
		return x + 1 + gutter, y + 1, width - gutter, max(0, height-2)
	})
	w.input.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		x, y := ev.Position()
		left, top, width, _ := w.input.GetRect()
		if action == tview.MouseLeftDown {
			w.closeCompletion()
			if w.vim.mode == vimVisual || w.vim.mode == vimVisualLine {
				w.setVimMode(vimNormal)
			}
		}
		if y == top && w.input.InRect(x, y) {
			if action == tview.MouseLeftDown {
				w.focus(sqlPanel)
			}
			if action == tview.MouseLeftClick && width >= 16 && x >= left+width-7 && x < left+width-3 {
				w.executeDraft()
			}
			return tview.MouseConsumed, nil
		}
		textX, textY, _, textHeight := w.input.GetInnerRect()
		if x > left && x < textX && y >= textY && y < textY+textHeight {
			// TextArea treats negative columns as the end of the row.
			ev = tcell.NewEventMouse(textX, y, ev.Buttons(), ev.Modifiers())
		}
		return action, ev
	})
}

func (w *workbench) configureClicks() {
	w.table.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		x, y := ev.Position()
		barX, barY, barWidth := w.resultTabBar()
		if y == barY && x >= barX && x < barX+barWidth {
			switch action {
			case tview.MouseLeftDown:
				return tview.MouseConsumed, nil
			case tview.MouseLeftClick, tview.MouseLeftDoubleClick:
				for i, label := range w.resultTabLabels(barWidth) {
					barX += runewidth.StringWidth(label)
					if x < barX {
						w.pendingKey = 0
						w.focus(resultPanel)
						w.selectResult(i)
						break
					}
				}
				return tview.MouseConsumed, nil
			}
		}
		if action == tview.MouseLeftClick {
			w.pendingKey = 0
			row, col := w.table.CellAt(x, y)
			if row < 1 || row > len(w.pageRows) || col < firstDataColumn || col >= w.table.GetColumnCount() {
				return tview.MouseConsumed, nil
			}
		}
		return action, ev
	})
	// tview times double clicks across the whole screen. Clicks on different
	// controls (or in a newly opened dialog) must still select the new target.
	lastX, lastY := -1, -1
	var lastDialog *dialog
	var lastClick time.Time
	var drag *tview.Flex
	w.app.SetMouseCapture(func(ev *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
		if w.active != nil || (ev != nil && ev.When().Before(w.lastOperation)) {
			if action == tview.MouseLeftUp {
				drag = nil
			}
			return nil, tview.MouseConsumed
		}
		if drag != nil {
			switch action {
			case tview.MouseMove:
				if ev != nil && w.dialog == nil {
					x, y := ev.Position()
					w.resizePanels(drag, x, y)
				}
			case tview.MouseLeftUp:
				drag = nil
			}
			// 松开时返回 nil，tview 就不会继续生成单击或双击。
			return nil, tview.MouseConsumed
		}
		if ev == nil {
			return nil, tview.MouseConsumed
		}
		if action == tview.MouseLeftDown && w.dialog == nil {
			drag = w.panelDividerAt(ev.Position())
			if drag != nil {
				lastClick = time.Time{}
				return nil, tview.MouseConsumed
			}
		}
		if action == tview.MouseLeftClick || action == tview.MouseLeftDoubleClick {
			x, y := ev.Position()
			now := time.Now()
			if x == lastX && y == lastY && w.dialog == lastDialog && now.Sub(lastClick) <= tview.DoubleClickInterval {
				action = tview.MouseLeftDoubleClick
				lastClick = time.Time{}
			} else {
				action = tview.MouseLeftClick
				lastX, lastY, lastDialog, lastClick = x, y, w.dialog, now
			}
		}
		if w.picking {
			return w.pickMouse(ev, action)
		}
		return ev, action
	})
}

func (w *workbench) panelDividerAt(mouseX, mouseY int) *tview.Flex {
	left, _, width, _ := w.left.GetRect()
	if mouseX == left+width-1 && w.left.InRect(mouseX, mouseY) {
		return w.panels
	}
	_, top, _, height := w.tree.GetRect()
	if height >= 2 && mouseY == top+height-1 && w.tree.InRect(mouseX, mouseY) {
		return w.left
	}
	_, top, _, height = w.input.GetRect()
	if height >= 2 && mouseY == top+height-1 && w.input.InRect(mouseX, mouseY) {
		return w.right
	}
	return nil
}

func (w *workbench) resizePanels(split *tview.Flex, mouseX, mouseY int) {
	x, y, width, height := split.GetInnerRect()
	size, total, minimum := mouseY-y+1, height, 3
	if split == w.panels {
		size, total, minimum = mouseX-x+1, width, 10
	}
	if total < 2*minimum {
		return
	}
	size = min(max(size, minimum), total-minimum)
	split.ResizeItem(split.GetItem(0), 0, size)
	split.ResizeItem(split.GetItem(1), 0, total-size)
}

func (w *workbench) resultTabBar() (x, y, width int) {
	_, _, _, height := w.table.GetRect()
	if len(w.results) < 2 || height < 3 {
		return 0, 0, 0
	}
	x, y, width, _ = w.table.GetInnerRect()
	return x, y - 1, width
}

func (w *workbench) resultTabLabels(width int) []string {
	var labels []string
	for i, tab := range w.results {
		label := fmt.Sprintf(" %d ", i+1)
		if tab.message != "" {
			label += "✗ "
		}
		width -= runewidth.StringWidth(label)
		if width < 0 {
			break
		}
		labels = append(labels, label)
	}
	return labels
}

func (w *workbench) focus(panel int) {
	w.app.SetFocus([]tview.Primitive{w.tree, w.input, w.table, w.historyTable}[panel])
}

func (w *workbench) setResultTitle(width int) {
	// Reserve space for the page and row range even with a long table name.
	position := ""
	info := w.pageInfo
	if len(w.results) > 1 {
		position = fmt.Sprintf(" %d/%d", w.resultIndex+1, len(w.results))
		if w.results[w.resultIndex].message != "" {
			info = " · 错误"
		}
	}
	if runewidth.StringWidth(w.source+position+info) > width-4 {
		info, _, _ = strings.Cut(info, " · 共 ")
	}
	source := runewidth.Truncate(w.source, max(1, width-4-runewidth.StringWidth(position+info)), "…")
	focused := w.dialog == nil && w.panel == resultPanel
	parts := strings.Split(info, " · ")
	for i, part := range parts {
		if strings.HasSuffix(part, " 行") && !strings.HasPrefix(part, "草稿 ") {
			if focused {
				parts[i] = "[#800000:yellow:b]" + part + "[black:yellow:b]"
			} else {
				parts[i] = "[red]" + part + "[-]"
			}
		}
	}
	styleFocusBorder(w.table.Box, tview.Escape(source)+position+strings.Join(parts, " · "), focused)
}

func styleFocusBorder(box *tview.Box, title string, focused bool) {
	if focused {
		box.SetBorderColor(focusColor).SetBorderAttributes(tcell.AttrBold).
			SetTitleColor(focusColor).SetTitle("[black:yellow:b] " + title + " ")
		return
	}
	box.SetBorderColor(tview.Styles.BorderColor).SetBorderAttributes(tcell.AttrNone).
		SetTitleColor(tview.Styles.TitleColor).SetTitle(" " + title + " ")
}

func (w *workbench) updatePanels() {
	styleFocusBorder(w.tree.Box, "结构", w.dialog == nil && w.panel == treePanel)
	styleFocusBorder(w.historyTable.Box, "历史", w.dialog == nil && w.panel == historyPanel)
	styleFocusBorder(w.input.Box, "SQL · "+vimModeNames[w.vim.mode], w.dialog == nil && w.panel == sqlPanel)
	hints := []string{"Enter 预览  ←→ 展收  n 建表  e 修改  D DDL  r 刷新  q 退出", "i/a/o 插入  v/V 选择  d/c/y 操作  p 粘贴  u 撤销  F5 执行  Esc 返回结构", "hjkl 移动  v/V 选区  yy 复制行  e 导出  PgUp/Dn 翻页  q 退出", "jk 移动  hl 滚动语句  Enter 填入 SQL 区  q 退出"}
	if w.panel == resultPanel && w.result != nil && w.result.edit != nil {
		hints[resultPanel] = "Enter 改值  n 新增  Del 删除  u 撤销  p 预览  v/V 选区  yy 复制行  e 导出"
	}
	if len(w.results) > 1 {
		hints[resultPanel] = "[ ] 结果  hjkl移动 v/V选区 yy复制 e导出 PgUp/Dn翻页 q退出"
		if w.result != nil && w.result.edit != nil {
			hints[resultPanel] = "[ ] 结果  Enter改 n增 Del删 u撤销 p预览 v/V选区 yy复制 e导出"
		}
	}
	switch w.vim.mode {
	case vimInsert:
		hints[sqlPanel] = "Esc 普通模式  Ctrl+Space 补全  F5 执行"
	case vimVisual, vimVisualLine:
		hints[sqlPanel] = "移动扩展选区  y 复制  d 删除  c 修改  F5 执行选区  Esc 取消"
	}
	if w.picking {
		hints[sqlPanel] = "↑↓ 选择  Enter/F5 执行  Esc 取消"
	}
	if w.panel == sqlPanel && len(w.completion.items) > 0 {
		w.footer.SetText("↑↓ 选择  Tab/Enter 补全  Esc 收起  F5 执行")
	} else {
		w.footer.SetText(hints[w.panel] + "  Tab 切换  F2 行数")
	}
}

func (w *workbench) executeDraft() {
	w.closeCompletion()
	query, _, _ := w.input.GetSelection()
	if query == "" {
		if w.startPick() {
			return
		}
		query = w.input.GetText()
	}
	w.submit(query)
}

func (w *workbench) key(e *tcell.EventKey) *tcell.EventKey {
	if e.Key() == operationWake {
		w.pollOperation()
		return nil
	}
	if op := w.active; op != nil {
		if e.Key() == tcell.KeyCtrlC && !e.When().Before(op.start) {
			op.cancel()
			w.operationStatus()
		}
		return nil
	}
	if e.When().Before(w.lastOperation) {
		return nil
	}

	if w.dialog != nil {
		if e.Key() == tcell.KeyEsc && !w.dialog.menuOpen() {
			w.dialog.onEscape()
			return nil
		}
		// Keep application-wide Ctrl-C from quitting through an open dialog.
		if e.Key() == tcell.KeyCtrlC {
			return nil
		}
		return e
	}
	if w.panel == sqlPanel {
		if w.picking && w.pickKey(e) {
			return nil
		}
		if w.vim.mode != vimInsert {
			if w.vimKey(e) {
				return nil
			}
		} else if w.completionKey(e) {
			return nil
		}
	}
	switch e.Key() {
	case tcell.KeyCtrlC:
		// q exits the workbench. A repeated cancel must never close it.
		return nil
	case tcell.KeyTab:
		w.focus((w.panel + 1) % 4)
		return nil
	case tcell.KeyBacktab:
		w.focus((w.panel + 3) % 4)
		return nil
	case tcell.KeyF2:
		w.pageSizeForm()
		return nil
	}
	if w.panel == sqlPanel {
		switch e.Key() {
		case tcell.KeyF5:
			w.executeDraft()
			return nil
		case tcell.KeyEsc:
			if w.vim.mode == vimInsert {
				w.leaveInsert()
			} else {
				w.focus(treePanel)
			}
			return nil
		}
		return e
	}
	if e.Rune() == 'q' {
		w.leaveRows(w.app.Stop)
		return nil
	}
	if w.panel == historyPanel {
		if e.Key() == tcell.KeyEnter {
			w.fillFromHistory()
			return nil
		}
		if w.historyKey(e) {
			return nil
		}
	}
	if w.panel == treePanel {
		node := w.tree.GetCurrentNode()
		switch e.Rune() {
		case 'n', 'e':
			if w.schemaEditor() == nil {
				w.footer.SetText(w.conn.Name() + " 暂不支持建表和改表")
			} else if e.Rune() == 'n' {
				(&schemaEditor{w: w}).tableForm(false)
			} else if node != nil {
				(&schemaEditor{w: w}).edit(node)
			}
			return nil
		case 'D':
			if node != nil {
				if rel, ok := nodeRelation(node); ok {
					w.showDDL(rel)
				}
			}
			return nil
		case 'r':
			if err := w.refresh(true); err != nil {
				w.showError(err)
			}
			return nil
		}
		if node == nil {
			return e
		}
		switch e.Key() {
		case tcell.KeyRight:
			w.expand(node)
			return nil
		case tcell.KeyLeft:
			w.setExpanded(node, false)
			return nil
		case tcell.KeyEnter:
			w.previewNode(node)
			return nil
		}
	}
	if w.panel == resultPanel {
		switch e.Rune() {
		case '[':
			w.switchResult(-1)
			return nil
		case ']':
			w.switchResult(1)
			return nil
		}
	}
	if w.panel == resultPanel && w.result != nil {
		if w.resultKey(e) || (w.result.edit != nil && w.rowKey(e)) {
			return nil
		}
	}
	return e
}

func (w *workbench) pageSizeForm() {
	field := tview.NewInputField().SetLabel("每页行数 ").SetText(strconv.Itoa(w.cfg.PageSize)).SetFieldBackgroundColor(tcell.ColorDefault)
	styleInputFocus(field)
	save := func() {
		n, err := strconv.Atoi(field.GetText())
		if err != nil || n <= 0 {
			w.dialog.status.SetText("请输入正整数")
			return
		}
		w.loadPage("调整每页行数", 0, n, func(page *result) {
			if w.configFile != "" {
				if err := savePageSize(w.configFile, w.cfg, n); err != nil {
					w.dialog.status.SetText("保存失败 " + displayText(err.Error()))
					return
				}
			}
			w.cfg.PageSize = n
			if page != nil {
				w.setPreviewPage(page, 0)
			}
			w.start = 0
			for i := range w.results {
				w.results[i].start = 0
			}
			if w.result != nil {
				w.drawPage()
			}
			w.back()
		})
	}
	field.SetDoneFunc(func(k tcell.Key) {
		if k == tcell.KeyEnter {
			save()
		}
	})
	hint := "Enter 保存  Esc 取消"
	if w.configFile == "" {
		hint = "Enter 应用于本次会话  Esc 取消"
	}
	w.openDialog("分页设置", field, hint, 44, 6)
}

func (w *workbench) refresh(force bool) error {
	version, err := w.conn.SchemaVersion()
	if err != nil {
		return err
	}
	if !force && version == w.schemaVersion {
		return nil
	}
	list, err := w.conn.Relations()
	if err != nil {
		return err
	}
	root := tview.NewTreeNode("")
	tables, views := treeNode("▾ 表"), treeNode("▾ 视图")
	root.AddChild(tables).AddChild(views)
	current := tables
	for _, obj := range list {
		group := tables
		if obj.Kind == "view" {
			group = views
		}
		node := treeNode("▸ " + tview.Escape(displayText(obj.Name))).SetReference(obj).SetExpanded(false)
		group.AddChild(node)
		if current == tables {
			current = node
		}
	}
	w.catalog = schemaCatalog{conn: w.conn, relations: list, cache: make(map[string][]db.Column), fkCache: make(map[string][]db.ForeignKey)}
	w.closeCompletion()
	w.tree.SetRoot(root).SetCurrentNode(current)
	w.schemaVersion = version
	return nil
}

func treeNode(label string) *tview.TreeNode {
	return tview.NewTreeNode(label).SetSelectedTextStyle(tcell.StyleDefault.Reverse(true))
}

func (w *workbench) setExpanded(node *tview.TreeNode, expanded bool) {
	if _, leaf := node.GetReference().(columnNode); leaf {
		return
	}
	_, label, _ := strings.Cut(node.GetText(), " ")
	marker := "▸ "
	if expanded {
		marker = "▾ "
	}
	node.SetText(marker + label).SetExpanded(expanded)
}

func (w *workbench) expand(node *tview.TreeNode) {
	if obj, ok := node.GetReference().(db.Relation); ok && len(node.GetChildren()) == 0 {
		cols, err := w.catalog.columns(obj.Name)
		if err != nil {
			w.showError(err)
			return
		}
		for _, c := range cols {
			text := displayText(c.Name) + "  " + displayText(c.Decl)
			if c.Comment != "" {
				text += "  -- " + displayText(c.Comment)
			}
			label := tview.Escape(text)
			node.AddChild(treeNode(label).SetReference(columnNode{table: obj, column: db.Column{Name: c.Name, Decl: c.Decl}}))
		}
	}
	w.setExpanded(node, true)
}

func (w *workbench) toggle(node *tview.TreeNode) {
	if node.IsExpanded() {
		w.setExpanded(node, false)
	} else {
		w.expand(node)
	}
}

func (w *workbench) previewNode(node *tview.TreeNode) {
	rel, ok := nodeRelation(node)
	if !ok {
		w.toggle(node)
		return
	}
	w.leaveRows(func() {
		w.clearSelection()
		closeOld := w.clearResults()
		w.source = "预览 · " + displayText(rel.Name)
		size := w.cfg.PageSize
		w.operate("预览中", func(ctx context.Context) func() {
			closeOld()
			base, err := w.conn.PreviewQuery(ctx, rel)
			var page *result
			var entry historyEntry
			if err == nil {
				page, entry, err = w.readPreviewPage(ctx, base, 0, size)
			}
			return func() {
				w.addHistory(entry)
				if err != nil {
					w.message(operationError("错误：", err))
				} else {
					w.results = []resultTab{{result: page, source: w.source}}
					w.showResult(0)
				}
				w.focus(resultPanel)
			}
		})
	})
}

type schemaTree struct {
	*tview.TreeView
	w *workbench
}

func (t *schemaTree) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	handle := t.TreeView.MouseHandler()
	return func(action tview.MouseAction, ev *tcell.EventMouse, focus func(tview.Primitive)) (bool, tview.Primitive) {
		x, y := ev.Position()
		left, top, width, height := t.GetInnerRect()
		if !t.InRect(x, y) {
			return false, nil
		}
		switch action {
		case tview.MouseScrollUp:
			t.Move(-1)
			return true, nil
		case tview.MouseScrollDown:
			t.Move(1)
			return true, nil
		case tview.MouseLeftClick, tview.MouseLeftDoubleClick:
			// Select the hit node before toggling it or running its preview.
		default:
			return handle(action, ev, focus)
		}
		if x < left || x >= left+width || y < top || y >= top+height || y-top+t.GetScrollOffset() >= t.GetRowCount() {
			return true, nil
		}
		handle(tview.MouseLeftClick, ev, focus)
		node := t.GetCurrentNode()
		if node != nil {
			_, leaf := node.GetReference().(columnNode)
			if !leaf && x == left+2*(node.GetLevel()-1) {
				if action == tview.MouseLeftClick {
					t.w.toggle(node)
				}
			} else if action == tview.MouseLeftDoubleClick {
				t.w.previewNode(node)
			}
		}
		return true, nil
	}
}

func (w *workbench) submit(query string) {
	statements := splitStatements(dialectOf(w.conn), query)
	if len(statements) > 0 {
		w.leaveRows(func() { w.runQuery(query, "查询结果", statements...) })
	}
}

// Editor submissions supply statement ranges for execution marks.
func (w *workbench) runQuery(query, source string, statements ...stmtRange) {
	w.executeQuery(query, source, statements, false)
}

func (w *workbench) executeQuery(query, source string, statements []stmtRange, replaceTab bool) {
	mark := len(statements) > 0
	if !mark {
		statements = []stmtRange{{0, len(query)}}
	}
	w.clearSelection()
	var closeOld func()
	if !replaceTab {
		closeOld = w.clearResults()
	}
	multi := len(statements) > 1
	size := w.cfg.PageSize
	w.operate("SQL 执行中", func(ctx context.Context) func() {
		if closeOld != nil {
			closeOld()
		}
		var tabs []resultTab
		var err error
		entries := make([]historyEntry, 0, len(statements))
		for i, s := range statements {
			sql := query
			if multi {
				sql = query[s.start:s.end]
			}
			start := time.Now()
			var r *result
			r, err = startQuery(ctx, w.conn, sql)
			if err == nil && r != nil {
				if multi && len(r.columns) == 0 {
					err = r.discard(ctx)
				} else {
					err = r.readPage(ctx, 0, size)
					if err == nil && i < len(statements)-1 && r.rows != nil {
						err = r.close()
						r.truncated = true
					}
					if err == nil {
						tabs = append(tabs, resultTab{result: r, source: source})
					}
				}
			}
			entries = append(entries, newHistoryEntry(sql, start, err))
			if err != nil {
				if multi {
					err = fmt.Errorf("第 %d 条语句执行失败：%w", i+1, err)
				}
				break
			}
		}
		return func() {
			if mark {
				for i, entry := range entries {
					s := statements[i]
					w.executedStatements[strings.TrimSpace(query[s.start:s.end])] = !entry.failed
				}
			}
			w.addHistory(entries...)
			if err != nil {
				msg := operationError("错误：", errors.Join(err, w.refresh(false)))
				tabs = append(tabs, resultTab{source: source, message: msg})
			}
			switch {
			case replaceTab && len(tabs) > 0:
				w.results[w.resultIndex] = tabs[0]
				w.showResult(w.resultIndex)
			case len(tabs) > 0:
				w.results = tabs
				w.showResult(len(tabs) - 1)
			default:
				w.source = source
				w.message("执行成功")
			}
			if err == nil {
				if err := w.refresh(false); err != nil {
					w.showError(err)
				}
			}
		}
	})
}

// Detach results on the event loop and close their cursors in the worker.
func (w *workbench) clearResults() func() {
	old := w.results
	w.results, w.result = nil, nil
	w.resultIndex, w.start = 0, 0
	return func() {
		for _, tab := range old {
			tab.result.close()
		}
	}
}

func (w *workbench) showResult(index int) {
	w.clearSelection()
	tab := w.results[index]
	w.resultIndex = index
	w.result, w.start, w.source = tab.result, tab.start, tab.source
	if tab.result != nil {
		w.drawPage()
	} else {
		w.message(tab.message)
	}
}

func (w *workbench) switchResult(direction int) {
	count := len(w.results)
	if count >= 2 {
		w.selectResult((w.resultIndex + direction + count) % count)
	}
}

func (w *workbench) selectResult(index int) {
	if index == w.resultIndex {
		return
	}
	w.leaveRows(func() {
		w.results[w.resultIndex].start = w.start
		r := w.result
		if r == nil || r.rows == nil {
			w.showResult(index)
			return
		}
		w.operate("切换结果中", func(context.Context) func() {
			r.close()
			r.truncated = true
			return func() { w.showResult(index) }
		})
	})
}

func (w *workbench) showError(err error) {
	w.message("错误：" + displayText(err.Error()))
}

func (w *workbench) message(s string) {
	w.pageRows = nil
	w.clearSelection()
	w.pageInfo = ""
	w.updatePanels()
	w.table.Clear().SetFixed(1, 0).SetBorders(false).SetSelectable(false, false).SetOffset(0, 0).Select(0, 0)
	w.table.SetCell(0, 0, tview.NewTableCell(tview.Escape(s)).SetSelectable(false))
}

func (w *workbench) drawPage() {
	r := w.result
	if len(r.columns) == 0 {
		w.message("执行成功")
		return
	}
	w.table.Clear().SetFixed(1, firstDataColumn).SetBorders(true).SetOffset(0, 0)
	w.table.SetCell(0, 0, tview.NewTableCell("行号").SetTextColor(tcell.ColorRed).SetAttributes(tcell.AttrBold).SetSelectable(false))
	for i, col := range r.columns {
		label := displayText(col)
		if r.edit != nil {
			field := r.edit.Fields[i]
			if field < 0 || r.edit.Table.Columns[field].Generated {
				label += "（只读）"
			}
		}
		w.table.SetCell(0, firstDataColumn+i, tview.NewTableCell(tview.Escape(label)).SetAttributes(tcell.AttrBold).SetSelectable(false))
	}
	count := min(w.cfg.PageSize, len(r.data)-r.localStart(w.start))
	w.pageRows = r.pageRowIDs(w.start, w.cfg.PageSize)
	w.table.SetSelectable(len(w.pageRows) > 0, len(w.pageRows) > 0)
	for i, row := range w.pageRows {
		label := "+"
		if row >= 0 {
			label = strconv.Itoa(w.start + i + 1)
		}
		w.table.SetCell(i+1, 0, tview.NewTableCell(label).SetTextColor(tcell.ColorRed).SetAlign(tview.AlignRight).SetSelectable(false))
		for j := range r.columns {
			cell := displayText(r.cellValue(row, j))
			if r.edit != nil {
				cell = displayCell(r.edit, row, j, cell)
			}
			w.table.SetCell(i+1, firstDataColumn+j, tview.NewTableCell(tview.Escape(cell)))
		}
	}
	w.pageInfo = fmt.Sprintf(" · 第 %d 页", w.start/w.cfg.PageSize+1)
	if count == 0 {
		w.pageInfo += " · 0 行"
	} else {
		w.pageInfo += fmt.Sprintf(" · %d–%d 行", w.start+1, w.start+count)
		if r.previewSQL != "" && count < w.cfg.PageSize {
			w.pageInfo += fmt.Sprintf(" · 共 %d 行", w.start+count)
		} else if r.previewSQL == "" && r.rows == nil && !r.truncated {
			w.pageInfo += fmt.Sprintf(" · 共 %d 行", len(r.data))
		}
	}
	if r.truncated {
		w.pageInfo += " · 仅缓存页"
	}
	if r.edit != nil && len(r.edit.Changes) > 0 {
		w.pageInfo += fmt.Sprintf(" · 草稿 %d 行", len(r.edit.Changes))
	}
	w.table.Select(min(1, len(w.pageRows)), firstDataColumn)
	w.updatePanels()
}

// rowEditor and schemaEditor return nil when the driver lacks the capability.
func (w *workbench) rowEditor() db.RowEditor {
	editor, _ := w.conn.(db.RowEditor)
	return editor
}

func (w *workbench) schemaEditor() db.SchemaEditor {
	editor, _ := w.conn.(db.SchemaEditor)
	return editor
}
