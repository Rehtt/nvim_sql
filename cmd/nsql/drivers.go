package main

import (
	"fmt"
	"os"

	"nvim_sql/internal/db"
	"nvim_sql/internal/db/mysql"
	"nvim_sql/internal/db/sqlite"
)

// drivers maps the .nsql driver field to a connection opener.
// Add an entry here to support another database.
var drivers = map[string]func(cfg config) (db.Conn, error){
	"sqlite": func(cfg config) (db.Conn, error) { return sqlite.Open(cfg.Path) },
	"mysql": func(cfg config) (db.Conn, error) {
		password := cfg.Password
		if cfg.PasswordEnv != "" {
			var ok bool
			if password, ok = os.LookupEnv(cfg.PasswordEnv); !ok {
				return nil, fmt.Errorf("环境变量 %s 未设置", cfg.PasswordEnv)
			}
		}
		return mysql.Open(mysql.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password, Database: cfg.Database})
	},
}

func openConn(cfg config) (db.Conn, error) {
	open, ok := drivers[cfg.Driver]
	if !ok {
		return nil, fmt.Errorf("不支持的 driver：%s", cfg.Driver)
	}
	return open(cfg)
}
