package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestReadConfigEmpty(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]*string{"missing": nil, "blank": ptr("\n  \n"), "comment": ptr("# 尚未配置\n")} {
		file := filepath.Join(dir, name+".nsql")
		if content != nil {
			if err := os.WriteFile(file, []byte(*content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := readConfig(file); !errors.Is(err, errEmptyConfig) {
			t.Errorf("%s: err = %v, want errEmptyConfig", name, err)
		}
	}
}

func ptr(s string) *string { return &s }

func TestWriteNewConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	for _, cfg := range []config{
		{Driver: "sqlite", Path: "data/app.sqlite3"},
		{Driver: "mysql", Host: "db", Port: 3307, User: "root", PasswordEnv: "PW", Database: "app"},
		{Driver: "postgres", User: "u", Password: "p", Database: "d", Schema: "s"},
	} {
		file := filepath.Join(dir, cfg.Driver+".nsql")
		if err := writeNewConfig(file, cfg); err != nil {
			t.Fatal(err)
		}
		got, _, err := readConfig(file)
		if err != nil {
			t.Fatalf("%s: %v", cfg.Driver, err)
		}
		if got.Driver != cfg.Driver || got.PageSize != defaultPageSize || got.User != cfg.User ||
			got.Password != cfg.Password || got.PasswordEnv != cfg.PasswordEnv || got.Database != cfg.Database {
			t.Errorf("%s: read back %+v", cfg.Driver, got)
		}
		if cfg.Driver == "sqlite" && got.Path != filepath.Join(dir, "data/app.sqlite3") {
			t.Errorf("path = %s", got.Path)
		}
		if err := writeNewConfig(file, cfg); err == nil {
			t.Errorf("%s: 非空文件不应被覆盖", cfg.Driver)
		}
	}
}

func runTestSetup(t *testing.T, file string) (*setup, <-chan error) {
	t.Helper()
	s := newSetup(file)
	screen := tcell.NewSimulationScreen("UTF-8")
	screen.SetSize(80, 24)
	s.app.SetScreen(screen)
	done := make(chan error, 1)
	go func() { done <- s.app.Run() }()
	t.Cleanup(s.app.Stop)
	return s, done
}

func TestSetupSQLite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new.nsql")
	s, done := runTestSetup(t, file)
	s.app.QueueUpdate(func() { s.v.path = "demo.sqlite3"; s.submit() })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("连接未完成")
	}
	if s.conn == nil {
		t.Fatal("没有返回连接")
	}
	defer s.conn.Close()
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "driver: sqlite\npath: demo.sqlite3\n" {
		t.Fatalf("文件内容 %q, err %v", data, err)
	}
	if want := filepath.Join(filepath.Dir(file), "demo.sqlite3"); s.cfg.Path != want {
		t.Errorf("path = %s, want %s", s.cfg.Path, want)
	}
}

func TestSetupErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new.nsql")
	s, _ := runTestSetup(t, file)
	cases := []struct {
		name string
		set  func()
		want string
	}{
		{"空路径", func() {}, "path"},
		{"密码重复", func() {
			s.v = setupValues{driver: "mysql", user: "u", database: "d", password: "p", passwordEnv: "E"}
		}, "只能填写一个"},
		{"端口", func() { s.v.port = "abc" }, "端口"},
	}
	for _, c := range cases {
		ch := make(chan string, 1)
		s.app.QueueUpdate(func() {
			c.set()
			s.submit()
			ch <- s.status.GetText(true)
		})
		if got := <-ch; !strings.Contains(got, c.want) {
			t.Errorf("%s: 状态 %q 不含 %q", c.name, got, c.want)
		}
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("出错时不应写文件")
	}
}

func TestSetupSwitchDriver(t *testing.T) {
	s, _ := runTestSetup(t, filepath.Join(t.TempDir(), "new.nsql"))
	ch := make(chan setupValues, 1)
	s.app.QueueUpdate(func() {
		s.form.GetFormItem(0).(*tview.DropDown).SetCurrentOption(1) // 排序后为 mysql、postgres、sqlite
		ch <- s.v
	})
	if v := <-ch; v.driver != "postgres" || v.port != "5432" || v.schema != "public" || v.host != "127.0.0.1" {
		t.Errorf("切换后 %+v", v)
	}
}

func TestSetupDatabaseCandidates(t *testing.T) {
	orig := databaseListers["mysql"]
	t.Cleanup(func() { databaseListers["mysql"] = orig })
	var got config
	databaseListers["mysql"] = func(cfg config) ([]string, error) {
		got = cfg
		return []string{"app", "app_test", "shop"}, nil
	}
	s, _ := runTestSetup(t, filepath.Join(t.TempDir(), "new.nsql"))
	type result struct {
		match  []string
		opened bool
		status string
	}
	ch := make(chan result, 1)
	s.app.QueueUpdate(func() {
		s.v = setupValues{driver: "mysql", host: "h", port: "3307", user: "u"}
		s.build("数据库") // 聚焦数据库字段，触发读取
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.app.QueueUpdate(func() { ch <- result{match: s.matchDatabases("APP")} })
		if r := <-ch; len(r.match) == 2 {
			if r.match[0] != "app" || r.match[1] != "app_test" {
				t.Fatalf("候选 %v", r.match)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("没有读取到数据库列表")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got.Host != "h" || got.Port != 3307 || got.User != "u" {
		t.Errorf("读取参数 %+v", got)
	}
	s.app.QueueUpdate(func() { ch <- result{match: s.matchDatabases("zzz"), opened: s.dbOpen} })
	if r := <-ch; len(r.match) != 0 || r.opened {
		t.Errorf("无匹配时 %+v", r)
	}
}

func TestSetupDatabaseListError(t *testing.T) {
	orig := databaseListers["mysql"]
	t.Cleanup(func() { databaseListers["mysql"] = orig })
	databaseListers["mysql"] = func(config) ([]string, error) { return nil, errors.New("拒绝连接") }
	s, _ := runTestSetup(t, filepath.Join(t.TempDir(), "new.nsql"))
	s.app.QueueUpdate(func() {
		s.v = setupValues{driver: "mysql", user: "u"}
		s.build("数据库")
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		ch := make(chan string, 1)
		s.app.QueueUpdate(func() { ch <- s.status.GetText(true) })
		if text := <-ch; strings.Contains(text, "读取数据库列表失败") && strings.Contains(text, "拒绝连接") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("状态行没有显示失败原因")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
