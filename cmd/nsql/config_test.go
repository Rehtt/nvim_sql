package main

import (
	"os"
	"path/filepath"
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
	if err != nil || got != cfg {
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
	if err != nil || got != cfg {
		t.Fatalf("保存页大小后配置不一致，错误 = %v", err)
	}
	if saved, err := os.ReadFile(file); err != nil || string(saved) != data+"page_size: 25\n" {
		t.Fatalf("保存结果 = %q，错误 = %v", saved, err)
	}
}
