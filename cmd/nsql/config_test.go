package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestReadSSHConfig(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, tt := range []struct {
		name, identityFile, want string
	}{
		{"相对路径", "keys/deploy", filepath.Join(dir, "keys", "deploy")},
		{"家目录", "~/.ssh/deploy", filepath.Join(home, ".ssh", "deploy")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(dir, "app.nsql")
			data := "driver: postgres\nuser: app\ndatabase: shop\nschema: sales\nssh:\n  host: bastion\n  port: 0\n  identity_file: " + tt.identityFile + "\n"
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, _, err := readConfig(file)
			if err != nil {
				t.Fatal(err)
			}
			if want := (sshConfig{Host: "bastion", IdentityFile: tt.want}); cfg.SSH != want {
				t.Fatalf("ssh = %+v，期望 %+v", cfg.SSH, want)
			}
			if got := cfg.target(); got != "app@127.0.0.1:5432/shop/sales via ssh bastion" {
				t.Errorf("连接目标 = %q", got)
			}
		})
	}
}

func TestReadSSHConfigErrors(t *testing.T) {
	const mysql = "driver: mysql\nuser: app\ndatabase: shop\n"
	for _, tt := range []struct {
		name, data, want string
	}{
		{"SQLite", "driver: sqlite\npath: app.sqlite3\nssh: {host: bastion}\n", "ssh 只用于 mysql 和 postgres"},
		{"缺少主机", mysql + "ssh: {user: deploy}\n", "ssh 配置需要 host"},
		{"小数端口", mysql + "ssh: {host: bastion, port: 22.5}\n", "ssh.port 必须为正整数"},
		{"字符串端口", mysql + "ssh: {host: bastion, port: wrong}\n", "ssh.port 必须为正整数"},
		{"负数端口", mysql + "ssh: {host: bastion, port: -1}\n", "ssh.port 必须在 0 到 65535 之间"},
		{"端口超出范围", mysql + "ssh: {host: bastion, port: 65536}\n", "ssh.port 必须在 0 到 65535 之间"},
		{"密码重复", mysql + "ssh: {host: bastion, password: secret, password_env: SSH_PWD}\n", "ssh.password 和 ssh.password_env 只能填写一个"},
		{"不是映射", mysql + "ssh: bastion\n", "cannot unmarshal"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "app.nsql")
			if err := os.WriteFile(file, []byte(tt.data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := readConfig(file); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误 = %v，期望包含 %q", err, tt.want)
			}
		})
	}
}

func TestWriteNewSSHConfig(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "app.nsql")
	if err := os.WriteFile(file, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	cfg := config{
		Driver:   "mysql",
		User:     "app",
		Database: "shop",
		PageSize: defaultPageSize,
		SSH: sshConfig{
			Host:         "bastion",
			Port:         2222,
			User:         "deploy",
			IdentityFile: "keys/deploy",
			Password:     "test-password",
		},
	}
	if err := checkConfig(&cfg, dir); err != nil {
		t.Fatal(err)
	}
	if err := writeNewConfig(file, cfg); err != nil {
		t.Fatal(err)
	}
	got, _, err := readConfig(file)
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("SSH 配置往返不一致，错误 = %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\nssh:\n") || strings.Contains(string(data), "password_env:") {
		t.Error("应写出 ssh 块并省略空字段")
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("文件权限 = %04o，期望 0600", perm)
	}
}

func TestSavePageSizeWithSSH(t *testing.T) {
	file := filepath.Join(t.TempDir(), "app.nsql")
	const data = "driver: mysql\nuser: app\ndatabase: shop\nssh:\n    host: bastion\n    identity_file: keys/deploy # 相对配置目录\n    password_env: SSH_PWD\n"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePageSize(file, cfg, 25); err != nil {
		t.Fatal(err)
	}
	cfg.PageSize = 25
	got, _, err := readConfig(file)
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("保存页大小后配置不一致，错误 = %v", err)
	}
	if saved, err := os.ReadFile(file); err != nil || string(saved) != data+"page_size: 25\n" {
		t.Fatalf("保存结果 = %q，错误 = %v", saved, err)
	}
}

func TestReadAgentConfigErrors(t *testing.T) {
	const plugin = "driver: demo-agent\n"
	const builtin = "driver: sqlite\npath: demo.db\n"
	for _, tt := range []struct {
		name, data, want string
	}{
		{"只填路径", "path: x.sqlite3\n", "配置需要 driver（可选 mysql、postgres、sqlite，或插件驱动名）"},
		{"驱动为空", "driver: ''\npage_size: 1\n", "配置需要 driver（可选 mysql、postgres、sqlite，或插件驱动名）"},
		{"误写 PostgreSQL 驱动名", "driver: postgresql\nhost: localhost\nuser: app\ndatabase: demo\n", "postgresql 不是内置驱动（内置：mysql、postgres、sqlite）。插件驱动请把连接参数写在 options 中"},
		{"路径穿越", "driver: ../demo\nhost: localhost\n", "[a-z0-9_-]+"},
		{"大写驱动", "driver: Demo\n", "[a-z0-9_-]+"},
		{"空格", `driver: "demo "`, "[a-z0-9_-]+"},
		{"插件配置含 host", plugin + "host: demo\n", "不使用 host"},
		{"插件配置含 ssh", plugin + "ssh: {}\n", "不使用 ssh"},
		{"插件配置含空字段", plugin + "port: null\n", "不使用 port"},
		{"合并进插件的连接字段", plugin + "<<: {host: ''}\n", "不使用 host"},
		{"内置驱动含 command", builtin + "command: [demo]\n", "command 和 options 只用于插件驱动"},
		{"内置驱动含空 options", builtin + "options: {}\n", "command 和 options 只用于插件驱动"},
		{"command 是标量", plugin + "command: demo\n", "YAML 字符串列表"},
		{"command 是空列表", plugin + "command: []\n", "YAML 字符串列表"},
		{"command 含数字", plugin + "command: [demo, 1]\n", "YAML 字符串列表"},
		{"command 首项为空", plugin + "command: ['']\n", "command 首项"},
		{"options 是列表", plugin + "options: [demo]\n", "options 必须是 YAML 映射"},
		{"options 含重复键", plugin + "options: {'16': a, 0x10: b}\n", "转换为字符串后有重复"},
		{"options 含非有限数字", plugin + "options: {limit: .inf}\n", "数字必须是有限值"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "app.nsql")
			if err := os.WriteFile(file, []byte(tt.data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := readConfig(file); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误 = %v，期望包含 %q", err, tt.want)
			}
		})
	}
}

func TestReadAgentOptions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "demo.nsql")
	const data = `driver: demo-1_agent
options:
  password: secret
  values: [null, {1: one, enabled: true, size: 1.5, count: 2}, 2026-12-11]
  3: three
`
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"password": "secret",
		"values":   []any{nil, map[string]any{"1": "one", "enabled": true, "size": 1.5, "count": 2}, "2026-12-11T00:00:00Z"},
		"3":        "three",
	}
	if !reflect.DeepEqual(cfg.Options, want) {
		t.Fatalf("options = %#v，期望 %#v", cfg.Options, want)
	}
	if got := cfg.target(); got != "demo-1_agent (agent)" {
		t.Errorf("连接目标 = %q", got)
	}
}

func TestFindAgentCommand(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "config with spaces")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	xdg, pathDir := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("PATH", pathDir)
	writeProgram := func(dir, name string, mode os.FileMode) string {
		t.Helper()
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file := filepath.Join(configDir, "app.nsql")
	read := func(command string) config {
		t.Helper()
		if err := os.WriteFile(file, []byte("driver: demo-agent\n"+command), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := readConfig(file)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	check := func(cfg config, want ...string) {
		t.Helper()
		if got, err := cfg.agentCommand(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("agent 程序和参数 = %q，错误 = %v，期望 %q", got, err, want)
		}
	}

	relative := writeProgram(filepath.Join(configDir, "agents"), "custom", 0700)
	check(read("command: [./agents/"+filepath.Base(relative)+", '--label=two words', '']\n"), relative, "--label=two words", "")
	explicit := writeProgram(pathDir, "custom-agent", 0700)
	check(read("command: [custom-agent, --verbose]\n"), explicit, "--verbose")

	cfg := read("")
	if err := openFile(file); err == nil || !strings.Contains(err.Error(), filepath.Join(xdg, "nsql", "drivers", "demo-agent")) ||
		!strings.Contains(err.Error(), "PATH 中的 nsql-driver-demo-agent") {
		t.Fatalf("查找不到 agent 时的错误 = %v", err)
	}
	inPath := writeProgram(pathDir, "nsql-driver-demo-agent", 0700)
	if runtime.GOOS != "windows" {
		writeProgram(filepath.Join(xdg, "nsql", "drivers"), "demo-agent", 0600)
	}
	check(cfg, inPath)
	inXDG := writeProgram(filepath.Join(xdg, "nsql", "drivers"), "demo-agent", 0700)
	if err := os.Chmod(inXDG, 0700); err != nil {
		t.Fatal(err)
	}
	check(cfg, inXDG)
	check(read("command: [custom-agent]\n"), explicit)

	userDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", userDir)
	t.Setenv("APPDATA", userDir)
	dir, err := os.UserConfigDir()
	if err != nil || (dir != userDir && !strings.HasPrefix(dir, userDir+string(filepath.Separator))) {
		t.Fatalf("测试用户配置目录 = %q，错误 = %v", dir, err)
	}
	check(cfg, writeProgram(filepath.Join(dir, "nsql", "drivers"), "demo-agent", 0700))
}

func TestSaveAgentPageSize(t *testing.T) {
	file := filepath.Join(t.TempDir(), "demo.nsql")
	const data = `driver: custom
command: [./agent, --verbose] # 本地驱动
options:
    path: demo.db # 相对配置目录
    nested: {keep: [1, true, null]}
page_size: 100 # 每页行数
`
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePageSize(file, cfg, 25); err != nil {
		t.Fatal(err)
	}
	cfg.PageSize = 25
	got, _, err := readConfig(file)
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("保存页大小后配置不一致，错误 = %v", err)
	}
	want := strings.Replace(data, "100", "25", 1)
	if saved, err := os.ReadFile(file); err != nil || string(saved) != want {
		t.Fatalf("保存结果 = %q，错误 = %v", saved, err)
	}
	for _, change := range []string{
		strings.Replace(want, "--verbose", "--quiet", 1),
		strings.Replace(want, "[1, true, null]", "[2, true, null]", 1),
	} {
		if err := os.WriteFile(file, []byte(change), 0600); err != nil {
			t.Fatal(err)
		}
		if err := savePageSize(file, cfg, 30); err == nil || !strings.Contains(err.Error(), "已被修改") {
			t.Fatalf("插件配置已被修改时保存页大小返回 %v", err)
		}
	}
}
