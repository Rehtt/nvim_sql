package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestSQLiteAgent(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "nsql-agent-sqlite")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./cmd/nsql-agent-sqlite")
	build.Dir = filepath.Join("..", "..")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建 SQLite agent：%v\n%s", err, output)
	}
	file := filepath.Join(t.TempDir(), "app.nsql")
	const relativeDB = "demo data.db"
	data := "driver: sqlite-agent\ncommand: [" + strconv.Quote(binary) + "]\noptions:\n    path: " + relativeDB + "\npage_size: 1\n"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	local := openTestDB(t, filepath.Join(filepath.Dir(file), relativeDB))
	execRowsSQL(t, local, "CREATE TABLE agent_users(id INTEGER PRIMARY KEY, name TEXT)")
	execRowsSQL(t, local, "INSERT INTO agent_users VALUES (1, 'Ada')")

	cfg, _, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := openConn(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Close 等待子进程退出，只有子进程正常结束时才返回成功。
		if err := conn.Close(); err != nil {
			t.Errorf("关闭 SQLite agent：%v", err)
		}
	})
	if conn.Dialect() != db.DialectSQLite {
		t.Errorf("SQLite agent 方言 = %v", conn.Dialect())
	}
	if _, ok := conn.(db.RowEditor); !ok {
		t.Error("SQLite agent 未提供 db.RowEditor")
	}
	relations, err := conn.Relations()
	if err != nil || !slices.Equal(relations, []db.Relation{{Name: "agent_users", Kind: "table"}}) {
		t.Fatalf("关系 = %v，错误 = %v", relations, err)
	}
	const query = "SELECT name FROM agent_users"
	cursor, err := conn.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	row, rowErr := db.Next(t.Context(), cursor)
	if err := cursor.Close(); err != nil {
		t.Fatal(err)
	}
	if rowErr != nil || !reflect.DeepEqual(row, []any{"Ada"}) {
		t.Fatalf("查询结果 = %v，错误 = %v", row, rowErr)
	}

	ui := startTerminalTest(t, newWorkbench(conn, file, cfg))
	if !strings.Contains(ui.row(0), "sqlite-agent (agent)") || !strings.Contains(ui.row(3), "agent_users") {
		t.Fatalf("工作台顶栏或结构树缺少 agent 信息\n%s\n%s", ui.row(0), ui.row(3))
	}
	ui.submit(t, query)
	if got := ui.w.table.GetCell(1, 1).Text; got != "Ada" {
		t.Fatalf("工作台查询结果 = %q", got)
	}
	ui.key(tcell.KeyF2)
	ui.key(tcell.KeyCtrlU)
	ui.paste("25")
	ui.key(tcell.KeyEnter)
	ui.sync(t)
	cfg.PageSize = 25
	saved, _, err := readConfig(file)
	if err != nil || !reflect.DeepEqual(saved, cfg) {
		t.Fatalf("F2 保存后插件配置不一致，错误 = %v", err)
	}
}

func TestAgentStartupError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("使用 sh 模拟启动失败")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent-dir-marker"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "app.nsql")
	const data = `driver: failing-agent
command:
    - sh
    - -c
    - test -f agent-dir-marker && echo boom >&2; exit 7
`
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if conn, err := openConn(cfg); err == nil {
		_ = conn.Close()
		t.Fatal("agent 退出时 openConn 返回成功")
	} else if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("启动失败错误缺少 stderr，或 agent 工作目录不正确：%v", err)
	}
}
