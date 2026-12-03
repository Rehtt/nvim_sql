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

func TestParseSetupDSN(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want setupValues
	}{
		{"mysql://u:p%40ss@[::1]:3307/app%20db", setupValues{driver: "mysql", host: "::1", port: "3307", user: "u", password: "p@ss", database: "app db"}},
		{"u:p?/@ss@tcp(localhost)/app%20db", setupValues{driver: "mysql", host: "localhost", port: "3306", user: "u", password: "p?/@ss", database: "app db"}},
		{"postgresql://u@db/app?search_path=Audit", setupValues{driver: "postgres", host: "db", port: "5432", user: "u", database: "app", schema: "audit"}},
		{"postgres://localhost", setupValues{driver: "postgres", host: "localhost", port: "5432", schema: "public"}},
		{"file:data/app%20db", setupValues{driver: "sqlite", path: "data/app db"}},
		{"file:///tmp/app%20db", setupValues{driver: "sqlite", path: "/tmp/app db"}},
	} {
		got, err := parseSetupDSN(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("parse(%q) = %+v, %v; want %+v", tc.raw, got, err, tc.want)
		}
	}
	for raw, message := range map[string]string{
		"postgres://u:secret@db/app?sslmode=require": "sslmode",
		"mysql://u:secret@db:65536/app":              "端口",
		"mysql://u:secret@db:oops/app":               "端口",
		"mysql://u:secret%zz@db/app":                 "转义",
		"u:secret@tcp(db:0)/app":                     "端口",
		"u:secret@tcp(db)/app?tls=false":             "tls",
		"u:secret@unix(/tmp/mysql.sock)/app":         "TCP",
		"postgres://db/app?search_path=a,b":          "search_path",
		"file:db?mode=ro":                            "mode",
		"file://remote/tmp/db":                       "本地",
		"unknown://u:secret@db/app":                  "类型",
	} {
		if _, err := parseSetupDSN(raw); err == nil || !strings.Contains(err.Error(), message) || strings.Contains(err.Error(), "secret") {
			t.Errorf("parse(%q) error = %v", raw, err)
		}
	}
}

func TestSetupDSNImport(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new.nsql")
	s, done := runTestSetup(t, file)
	marker := make(chan struct{}, 1)
	s.app.QueueUpdate(func() {
		capture := s.app.GetInputCapture()
		s.app.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
			if e.Key() == tcell.KeyF12 {
				marker <- struct{}{}
				return nil
			}
			return capture(e)
		})
		s.v.path = "original.db"
		s.build("数据库路径")
		s.app.SetFocus(s.form.SetFocus(s.form.GetFormItemCount() + s.form.GetButtonIndex("从 DSN 填写")))
	})
	key := func(k tcell.Key) { s.app.QueueEvent(tcell.NewEventKey(k, 0, tcell.ModNone)) }
	paste := func(text string) {
		s.app.QueueEvent(tcell.NewEventPaste(true))
		for _, r := range text {
			s.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
		}
		s.app.QueueEvent(tcell.NewEventPaste(false))
	}
	check := func(f func()) {
		t.Helper()
		key(tcell.KeyF12)
		select {
		case <-marker:
			s.app.QueueUpdate(f)
		case <-time.After(3 * time.Second):
			t.Fatal("表单没有响应")
		}
	}
	key(tcell.KeyEnter)
	const invalid = "mysql://db/app?tls=true"
	paste(invalid)
	key(tcell.KeyEnter)
	check(func() {
		if s.v.path != "original.db" || s.dsnInput == nil || s.dsnInput.GetText() != invalid {
			t.Error("解析失败后应保留输入和原表单")
		}
	})
	key(tcell.KeyEscape)
	check(func() {
		if s.dsnInput != nil || s.v.path != "original.db" {
			t.Error("Esc 应返回原表单")
		}
	})
	key(tcell.KeyEnter)
	paste("mysql://u:secret@db/first")
	key(tcell.KeyEnter)
	check(func() {
		if s.v.database != "first" || s.v.password != "secret" || s.dsnInput != nil {
			t.Error("MySQL 字段未回填")
		}
		s.dbs = []string{"first"}
		s.dbKey = "old"
		s.openDSN()
	})
	paste("file:imported.sqlite3")
	key(tcell.KeyEnter)
	check(func() {
		if s.v != (setupValues{driver: "sqlite", path: "imported.sqlite3"}) || len(s.dbs) != 0 || s.dbKey != "" || s.dbField != nil {
			t.Error("SQLite 导入后字段或候选错误")
			return
		}
		s.app.SetFocus(s.form.SetFocus(s.form.GetFormItemCount() + s.form.GetButtonIndex("测试连接")))
	})
	key(tcell.KeyEnter)
	check(func() {})
	if status := waitSetupTest(t, s); status != "测试连接成功" {
		t.Fatalf("测试 DSN 回填的连接：%s", status)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(file), "imported.sqlite3")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("测试连接后配置文件应不存在，得到 %v", err)
	}
	s.app.QueueUpdate(func() {
		s.form.GetFormItemByLabel("数据库路径").(*tview.InputField).SetText("edited.sqlite3")
	})
	key(tcell.KeyRight)
	key(tcell.KeyEnter)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("保存超时")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(file), "edited.sqlite3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("保存时不应创建数据库，得到 %v", err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "driver: sqlite\npath: edited.sqlite3\n" {
		t.Fatalf("保存的内容 %q, %v", data, err)
	}
	cfg, _, err := readConfig(file)
	if err != nil || cfg.Path != filepath.Join(filepath.Dir(file), "edited.sqlite3") {
		t.Fatalf("保存的路径 %q, %v", cfg.Path, err)
	}
	conn, err := openConn(cfg)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
