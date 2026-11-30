package main

import (
	"fmt"
	"os"

	"nvim_sql/internal/db"
	"nvim_sql/internal/db/mysql"
	"nvim_sql/internal/db/postgres"
	"nvim_sql/internal/db/sqlite"
)

// drivers maps the .nsql driver field to a connection opener.
// Add an entry here to support another database.
var drivers = map[string]func(cfg config) (db.Conn, error){
	"sqlite": func(cfg config) (db.Conn, error) { return sqlite.Open(cfg.Path) },
	"mysql": func(cfg config) (db.Conn, error) {
		password, err := cfg.password()
		if err != nil {
			return nil, err
		}
		return mysql.Open(mysql.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password, Database: cfg.Database})
	},
	"postgres": func(cfg config) (db.Conn, error) {
		password, err := cfg.password()
		if err != nil {
			return nil, err
		}
		return postgres.Open(postgres.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password, Database: cfg.Database, Schema: cfg.Schema})
	},
}

// password 返回明文密码，或 password_env 指向的环境变量的值。
func (c config) password() (string, error) {
	if c.PasswordEnv == "" {
		return c.Password, nil
	}
	password, ok := os.LookupEnv(c.PasswordEnv)
	if !ok {
		return "", fmt.Errorf("环境变量 %s 未设置", c.PasswordEnv)
	}
	return password, nil
}

func openConn(cfg config) (db.Conn, error) {
	open, ok := drivers[cfg.Driver]
	if !ok {
		return nil, fmt.Errorf("不支持的 driver：%s", cfg.Driver)
	}
	return open(cfg)
}
