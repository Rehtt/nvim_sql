package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nvim_sql/internal/db"

	"golang.org/x/term"
)

// version 在编译时通过 -ldflags "-X main.version=..." 注入，格式为 tag-git短hash。
var version = "dev"

func run(args []string) error {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println(version)
		return nil
	}
	if len(args) != 1 || args[0] == "" {
		return fmt.Errorf("用法: nsql <.nsql 配置或 .sqlite3 数据库路径>\n      nsql --version")
	}
	err := openFile(args[0])
	if err == nil {
		return nil
	}
	fmt.Fprintf(os.Stderr, "错误: %s\n按 q 返回\n", displayText(err.Error()))
	fd := int(os.Stdin.Fd())
	state, rawErr := term.MakeRaw(fd)
	if rawErr != nil {
		return err
	}
	defer term.Restore(fd, state)
	var key [1]byte
	for {
		if _, err := io.ReadFull(os.Stdin, key[:]); err != nil {
			return err
		}
		if key[0] == 'q' || key[0] == 3 {
			return nil
		}
	}
}

func openFile(path string) error {
	if filepath.Ext(path) == ".sqlite3" {
		dbPath, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		return runSession("", config{Driver: "sqlite", Path: dbPath, PageSize: defaultPageSize})
	}
	cfg, _, err := readConfig(path)
	if errors.Is(err, errEmptyConfig) {
		var conn db.Conn
		if cfg, conn, err = runSetup(path); err != nil || conn == nil {
			return err
		}
		defer conn.Close()
		return runWorkbench(conn, path, cfg)
	}
	if err != nil {
		return err
	}
	return runSession(path, cfg)
}

func runSession(configFile string, cfg config) error {
	conn, err := openConn(cfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	return runWorkbench(conn, configFile, cfg)
}

func runWorkbench(conn db.Conn, configFile string, cfg config) error {
	w := newWorkbench(conn, configFile, cfg)
	if err := w.refresh(true); err != nil {
		return err
	}
	defer func() { w.result.close() }()
	return w.app.Run()
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
