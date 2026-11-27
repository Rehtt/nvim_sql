package main

import (
	"context"
	"database/sql"
)

type relation struct{ name, kind string }
type column struct{ name, decl string }
type columnNode struct {
	table  relation
	column column
}

func relations(conn *sql.Conn) ([]relation, error) {
	rows, err := conn.QueryContext(context.Background(), `SELECT name,type FROM pragma_table_list
 WHERE schema='main' AND type IN ('table','virtual','view') AND name NOT GLOB 'sqlite_*'
 ORDER BY name COLLATE NOCASE, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []relation
	for rows.Next() {
		var r relation
		if err := rows.Scan(&r.name, &r.kind); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func columns(conn *sql.Conn, name string) ([]column, error) {
	rows, err := conn.QueryContext(context.Background(), `SELECT name, type FROM pragma_table_xinfo(?, 'main') WHERE hidden != 1 ORDER BY cid`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.decl); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func previewQuery(name string) string {
	return "SELECT * FROM main." + quoteName(name)
}
