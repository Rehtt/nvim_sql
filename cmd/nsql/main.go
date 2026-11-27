package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/term"
)

func run(args []string) error {
	if len(args) != 1 || args[0] == "" {
		return fmt.Errorf("用法: nsql <配置文件路径>")
	}
	path, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}

	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("进入终端输入模式失败: %w", err)
	}
	defer term.Restore(fd, state)

	fmt.Printf("nvim_sql\r\n配置文件: %s\r\n按 q 退出\r\n", strconv.QuoteToGraphic(path))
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

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
