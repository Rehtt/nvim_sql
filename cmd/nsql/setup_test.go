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
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "\nssh:") {
			t.Errorf("%s: 未配置 SSH 时不应写出 ssh 键", cfg.Driver)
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

func waitSetupTest(t *testing.T, s *setup) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status string
		s.app.QueueUpdate(func() {
			if !s.testing {
				status = s.status.GetText(true)
			}
		})
		if status != "" {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatal("测试连接超时")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSetupSQLiteRetry(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "new.nsql")
	s, _ := runTestSetup(t, file)
	for _, tc := range []struct{ path, want string }{
		{"missing/demo.sqlite3", "测试连接失败："},
		{"demo.sqlite3", "测试连接成功"},
	} {
		s.app.QueueUpdate(func() {
			s.form.GetFormItemByLabel("数据库路径").(*tview.InputField).SetText(tc.path)
			s.testConnection()
		})
		got := waitSetupTest(t, s)
		if !strings.Contains(got, tc.want) || strings.HasSuffix(got, "失败：") {
			t.Fatalf("测试 %q 后的状态 %q", tc.path, got)
		}
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("测试后配置文件应不存在，得到 %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "demo.sqlite3")); err != nil {
		t.Fatalf("测试应在配置文件所在目录创建 SQLite 数据库：%v", err)
	}
}

func TestSetupSaveOffline(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new.nsql")
	s, done := runTestSetup(t, file)
	// 未设置的密码环境变量会让任何连接尝试失败。
	const env = "NSQL_SETUP_TEST_MISSING_PASSWORD"
	t.Setenv(env, "")
	if err := os.Unsetenv(env); err != nil {
		t.Fatal(err)
	}
	s.app.QueueUpdate(func() {
		s.v = setupValues{driver: "postgres", host: "127.0.0.1", port: "1", user: "u", database: "offline", passwordEnv: env}
		s.save()
	})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("保存未退出")
	}
	cfg, _, err := readConfig(file)
	if err != nil || cfg.Database != "offline" || cfg.PasswordEnv != env || cfg.Port != 1 {
		t.Fatalf("保存的配置 %+v, %v", cfg, err)
	}
}

func TestSetupErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new.nsql")
	s, _ := runTestSetup(t, file)
	for _, tc := range []struct {
		name   string
		values setupValues
		want   string
	}{
		{"空路径", setupValues{driver: "sqlite"}, "path"},
		{"密码重复", setupValues{driver: "mysql", user: "u", database: "d", password: "p", passwordEnv: "E"}, "只能填写一个"},
		{"端口", setupValues{driver: "postgres", port: "abc"}, "端口"},
		{"端口超出范围", setupValues{driver: "postgres", port: "65536"}, "65535"},
		{"SSH 端口", setupValues{driver: "mysql", user: "u", database: "d", sshHost: "bastion", sshPort: "abc"}, "SSH 端口必须是数字"},
	} {
		s.app.QueueUpdate(func() {
			s.v = tc.values
			for _, action := range []func(){s.testConnection, s.save} {
				s.status.SetText("")
				action()
				if got := s.status.GetText(true); !strings.Contains(got, tc.want) || s.v != tc.values {
					t.Errorf("%s: 状态 %q，字段 %+v", tc.name, got, s.v)
				}
			}
		})
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("无效字段不应写入配置，得到 %v", err)
	}

	const existing = "driver: sqlite\npath: existing.db\n"
	if err := os.WriteFile(file, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	s.app.QueueUpdate(func() {
		s.v = setupValues{driver: "sqlite", path: "mine.db"}
		s.build("数据库路径")
		s.save()
		field := s.form.GetFormItemByLabel("数据库路径").(*tview.InputField)
		if field.GetText() != "mine.db" || !strings.Contains(s.status.GetText(true), "已被修改") {
			t.Error("文件冲突时应显示原因并保留输入")
		}
	})
	if data, err := os.ReadFile(file); err != nil || string(data) != existing {
		t.Fatalf("冲突后的文件 %q，%v", data, err)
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

func TestSetupSSHPage(t *testing.T) {
	s, _ := runTestSetup(t, filepath.Join(t.TempDir(), "new.nsql"))
	marker := make(chan struct{}, 1)
	const sshLabel = "SSH 隧道"
	var saved setupValues
	s.app.QueueUpdateDraw(func() {
		capture := s.app.GetInputCapture()
		s.app.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
			if e.Key() == tcell.KeyF12 {
				marker <- struct{}{}
				return nil
			}
			return capture(e)
		})
		if s.form.GetFormItemByLabel(advancedLabel) != nil {
			t.Error("SQLite 不应显示高级选项")
		}
		s.form.GetFormItem(0).(*tview.DropDown).SetCurrentOption(0)
		checkbox, ok := s.form.GetFormItemByLabel(advancedLabel).(*tview.Checkbox)
		if !ok || checkbox.IsChecked() || s.advanced || s.form.GetFormItemByLabel(sshLabel) != nil {
			t.Error("MySQL 的高级选项应默认收起")
		}
		s.app.SetFocus(s.form.SetFocus(s.form.GetFormItemIndex(advancedLabel)))
	})
	key := func(k tcell.Key) { s.app.QueueEvent(tcell.NewEventKey(k, 0, tcell.ModNone)) }
	check := func(f func()) {
		t.Helper()
		key(tcell.KeyF12)
		select {
		case <-marker:
			s.app.QueueUpdateDraw(f)
		case <-time.After(3 * time.Second):
			t.Fatal("表单没有响应")
		}
	}
	key(tcell.KeyEnter)
	key(tcell.KeyTab)
	var mouseX, mouseY int
	check(func() {
		entry, ok := s.form.GetFormItemByLabel(sshLabel).(*tview.TextView)
		if !ok || entry.GetText(false) != "未启用" || !entry.HasFocus() {
			t.Error("展开后应能聚焦只读的 SSH 摘要，初始显示未启用")
			return
		}
		mouseX, mouseY, _, _ = entry.GetRect()
	})
	key(tcell.KeyEnter)
	check(func() {
		if s.sshForm == nil || s.frame.GetTitle() != " [::b]SSH 隧道 " {
			t.Error("按 Enter 应打开 SSH 页面")
			return
		}
		f := s.sshForm
		f.GetFormItemByLabel("端口").(*tview.InputField).SetText("2222")
		s.app.SetFocus(f.SetFocus(f.GetFormItemCount() + f.GetButtonIndex("完成")))
	})
	key(tcell.KeyEnter)
	check(func() {
		if s.sshForm == nil || !strings.Contains(s.frame.GetItem(1).(*tview.TextView).GetText(true), "请填写 SSH 主机") || s.v.sshPort != "" {
			t.Error("只填写端口时应显示错误、留在 SSH 页面并保留原值")
			return
		}
		s.sshForm.GetFormItemByLabel("主机").(*tview.InputField).SetText("bastion")
		s.sshForm.GetFormItemByLabel("用户").(*tview.InputField).SetText("deploy")
	})
	key(tcell.KeyEnter)
	check(func() {
		saved = s.v
		entry, ok := s.form.GetFormItemByLabel(sshLabel).(*tview.TextView)
		if s.sshForm != nil || s.frame.GetTitle() != setupTitle || !s.advanced ||
			s.v.sshHost != "bastion" || s.v.sshPort != "2222" || s.v.sshUser != "deploy" ||
			!s.form.GetFormItemByLabel(advancedLabel).HasFocus() || !ok || entry.GetText(false) != "deploy@bastion:2222" {
			t.Error("完成后应写回 SSH 字段并聚焦高级选项，摘要应显示 deploy@bastion:2222")
		}
	})
	s.app.QueueEvent(tcell.NewEventMouse(mouseX, mouseY, tcell.Button1, tcell.ModNone))
	s.app.QueueEvent(tcell.NewEventMouse(mouseX, mouseY, tcell.ButtonNone, tcell.ModNone))
	check(func() {
		f := s.sshForm
		if f == nil {
			t.Error("单击 SSH 摘要应打开 SSH 页面")
			return
		}
		f.GetFormItemByLabel("主机").(*tview.InputField).SetText("discard")
		s.app.SetFocus(f.SetFocus(f.GetFormItemCount() + f.GetButtonIndex("返回")))
	})
	key(tcell.KeyEnter)
	check(func() {
		if s.sshForm != nil || s.v != saved {
			t.Error("返回应丢弃修改")
		}
		s.openSSH()
		s.sshForm.GetFormItemByLabel("密码").(*tview.InputField).SetText("discard")
	})
	key(tcell.KeyEscape)
	check(func() {
		if s.sshForm != nil || s.v != saved {
			t.Error("Esc 应丢弃修改并返回主表单")
		}
	})
	key(tcell.KeyEnter)
	check(func() {
		label := advancedLabel + "（SSH 已启用）"
		checkbox, ok := s.form.GetFormItemByLabel(label).(*tview.Checkbox)
		if !ok || checkbox.IsChecked() || !checkbox.HasFocus() || s.form.GetFormItemByLabel(sshLabel) != nil {
			t.Error("收起后应显示 SSH 已启用，并保留高级选项的焦点")
		}
		s.v.sshIdentity, s.v.sshPassword, s.v.sshPasswordEnv = "id", "secret", "SSH_ENV"
		before := s.v
		s.form.GetFormItem(0).(*tview.DropDown).SetCurrentOption(2)
		s.v.path = "local.db"
		cfg, err := s.v.checkedConfig(s.file)
		if err != nil || cfg.SSH != (sshConfig{}) || s.form.GetFormItemByLabel(label) != nil {
			t.Error("切换到 SQLite 应隐藏并忽略 SSH 配置")
		}
		s.form.GetFormItem(0).(*tview.DropDown).SetCurrentOption(0)
		s.v.path = before.path
		if s.v != before {
			t.Error("切回 MySQL 后应保留 SSH 字段")
		}
		s.openSSH()
		f := s.sshForm
		s.app.SetFocus(f.SetFocus(f.GetFormItemCount() + f.GetButtonIndex("停用")))
	})
	key(tcell.KeyEnter)
	check(func() {
		if s.sshForm != nil || s.v.sshHost != "" || s.v.sshPort != "" || s.v.sshUser != "" ||
			s.v.sshIdentity != "" || s.v.sshPassword != "" || s.v.sshPasswordEnv != "" {
			t.Error("停用应清空全部 SSH 字段")
		}
	})
}

func TestSetupSaveSSH(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "new.nsql")
	s, done := runTestSetup(t, file)
	s.app.QueueUpdate(func() {
		s.v = setupValues{
			driver: "mysql", user: "u", database: "d",
			sshHost: " bastion ", sshPort: " 2222 ", sshUser: " deploy ", sshIdentity: " keys/id ", sshPassword: " secret ",
		}
		s.save()
	})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("保存未退出")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\nssh:\n") || !strings.Contains(string(data), "identity_file: keys/id\n") {
		t.Errorf("应保存 ssh 块和相对私钥路径，得到 %q", data)
	}
	cfg, _, err := readConfig(file)
	want := sshConfig{Host: "bastion", Port: 2222, User: "deploy", IdentityFile: filepath.Join(dir, "keys/id"), Password: " secret "}
	if err != nil || cfg.SSH != want {
		t.Errorf("读回的 SSH 配置 %+v，%v，期望 %+v", cfg.SSH, err, want)
	}
}

func TestSetupDSNPreservesSSH(t *testing.T) {
	s, _ := runTestSetup(t, filepath.Join(t.TempDir(), "new.nsql"))
	s.app.QueueUpdate(func() {
		s.v = setupValues{
			driver: "mysql", sshHost: "bastion", sshPort: "2222", sshUser: "deploy",
			sshIdentity: "id", sshPassword: "secret", sshPasswordEnv: "SSH_ENV",
		}
		s.build("")
		s.openDSN()
		input := s.dsnInput.SetText("postgres://u@db/newdb")
		input.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), nil)
		want := setupValues{
			driver: "postgres", host: "db", user: "u", database: "newdb", port: "5432", schema: "public",
			sshHost: "bastion", sshPort: "2222", sshUser: "deploy", sshIdentity: "id", sshPassword: "secret", sshPasswordEnv: "SSH_ENV",
		}
		if s.dsnInput != nil || s.v != want || s.advanced || s.form.GetFormItemByLabel(advancedLabel+"（SSH 已启用）") == nil {
			t.Errorf("DSN 应回填数据库字段并保留 SSH 字段，得到 %+v", s.v)
		}
	})
}

func TestSetupDatabaseCandidates(t *testing.T) {
	orig := databaseListers["mysql"]
	t.Cleanup(func() { databaseListers["mysql"] = orig })
	calls := make(chan config, 2)
	databaseListers["mysql"] = func(cfg config) ([]string, error) {
		calls <- cfg
		return []string{"app", "app_test", "shop"}, nil
	}
	dir := t.TempDir()
	s, _ := runTestSetup(t, filepath.Join(dir, "new.nsql"))
	type result struct {
		match  []string
		opened bool
		status string
	}
	ch := make(chan result, 1)
	s.app.QueueUpdate(func() {
		s.v = setupValues{
			driver: "mysql", host: "h", port: "3307", user: "u",
			sshHost: " bastion ", sshPort: "2222", sshUser: " deploy ", sshIdentity: "keys/id", sshPasswordEnv: " SSH_ENV ",
		}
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
	got := <-calls
	ssh := sshConfig{
		Host: "bastion", Port: 2222, User: "deploy", IdentityFile: filepath.Join(dir, "keys/id"), PasswordEnv: "SSH_ENV",
	}
	if got.Host != "h" || got.Port != 3307 || got.User != "u" || got.SSH != ssh {
		t.Errorf("读取参数 %+v", got)
	}
	s.app.QueueUpdate(func() { ch <- result{match: s.matchDatabases("zzz"), opened: s.dbOpen} })
	if r := <-ch; len(r.match) != 0 || r.opened {
		t.Errorf("无匹配时 %+v", r)
	}
	s.app.QueueUpdate(func() {
		key := s.dbKey
		s.v.sshPort = "invalid"
		s.loadDatabases()
		if s.dbKey != key {
			t.Error("SSH 参数无效时不应读取数据库列表")
		}
		s.v.sshPort = "2222"
		s.v.sshIdentity = "keys/other"
		s.loadDatabases()
		if s.dbKey == key {
			t.Error("只修改 SSH 私钥路径也应更换缓存键")
		}
	})
	select {
	case cfg := <-calls:
		ssh.IdentityFile = filepath.Join(dir, "keys/other")
		if cfg.SSH != ssh {
			t.Errorf("重新读取使用的 SSH 配置 %+v，期望 %+v", cfg.SSH, ssh)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("修改 SSH 字段后没有重新读取数据库列表")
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
