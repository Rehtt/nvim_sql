package main

import (
	"fmt"

	"nvim_sql/internal/db"
	"nvim_sql/internal/db/sqlite"
)

// drivers maps the .nsql driver field to a connection opener.
// Add an entry here to support another database.
var drivers = map[string]func(cfg config) (db.Conn, error){
	"sqlite": func(cfg config) (db.Conn, error) { return sqlite.Open(cfg.Path) },
}

func openConn(cfg config) (db.Conn, error) {
	open, ok := drivers[cfg.Driver]
	if !ok {
		return nil, fmt.Errorf("不支持的 driver：%s", cfg.Driver)
	}
	return open(cfg)
}
