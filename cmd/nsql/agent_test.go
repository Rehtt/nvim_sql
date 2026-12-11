package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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

func TestAgentHandshakeTimeout(t *testing.T) {
	const marker = "已收到 initialize，等待中"
	if os.Getenv("NSQL_TEST_HANG_INITIALIZE") == "1" {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || !strings.Contains(line, `"method":"initialize"`) {
			t.Fatalf("读取 initialize：%q，%v", line, err)
		}
		if err := os.WriteFile("agent.pid", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(os.Stderr, marker)
		time.Sleep(15 * time.Second)
		return
	}

	t.Setenv("NSQL_TEST_HANG_INITIALIZE", "1")
	previous := agentHandshakeTimeout
	agentHandshakeTimeout = time.Second
	t.Cleanup(func() { agentHandshakeTimeout = previous })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	started := time.Now()
	conn, err := openConn(config{
		Driver: "hanging-agent", configDir: dir,
		Command: []string{binary, "-test.run=^TestAgentHandshakeTimeout$"},
	})
	if conn != nil {
		_ = conn.Close()
		t.Fatal("握手超时后仍返回连接")
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "握手超时") || !strings.HasSuffix(err.Error(), marker) {
		t.Fatalf("期望握手超时错误及 stderr 尾部，得到 %v", err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("握手耗时 %s，应在测试进程自行退出前返回", elapsed)
	}
	// Unix 可以用信号 0 检查子进程是否已被回收。
	if runtime.GOOS != "windows" {
		data, err := os.ReadFile(filepath.Join(dir, "agent.pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil {
			t.Fatal(err)
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		defer process.Release()
		if err := process.Signal(syscall.Signal(0)); !errors.Is(err, os.ErrProcessDone) {
			t.Fatalf("检查超时的 agent 进程 %d：%v，期望进程已退出", pid, err)
		}
	}
}
