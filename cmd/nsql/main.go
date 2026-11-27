package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/term"
)

func run(args []string) error {
	if len(args) != 1 || args[0] == "" {
		return fmt.Errorf("用法: nsql <.nsql 配置或 .sqlite3 数据库路径>")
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
	if err != nil {
		return err
	}
	return runSession(path, cfg)
}

func runSession(configFile string, cfg config) error {
	db, err := sql.Open("sqlite3", cfg.Path)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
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
