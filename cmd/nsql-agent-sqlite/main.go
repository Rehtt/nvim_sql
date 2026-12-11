package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Rehtt/nvim_sql/internal/db/sqlite"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

func main() {
	nsqlagent.Main(func(_ context.Context, p nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		path, ok := p.Options["path"].(string)
		if !ok || path == "" {
			return nil, errors.New("SQLite agent 需要字符串选项 path")
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(p.ConfigDir, path)
		}
		return sqlite.Open(path)
	})
}
