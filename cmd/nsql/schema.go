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

// Each catalog belongs to the connection whose schema tree it describes.
type schemaCatalog struct {
	conn      *sql.Conn
	relations []relation
	cache     map[string][]editColumn
}

func (s *schemaCatalog) columns(name string) ([]editColumn, error) {
	key := identifierKey(name)
	if cols, ok := s.cache[key]; ok {
		return cols, nil
	}
	cols, err := readSchemaColumns(s.conn, name)
	if err == nil {
		s.cache[key] = cols
	}
	return cols, err
}

func columns(conn *sql.Conn, name string) ([]column, error) {
	cols, err := readSchemaColumns(conn, name)
	var list []column
	for _, c := range cols {
		list = append(list, column{c.name, c.decl})
	}
	return list, err
}

func readSchemaColumns(conn *sql.Conn, name string) ([]editColumn, error) {
	rows, err := conn.QueryContext(context.Background(), `SELECT name, type, hidden != 0 FROM pragma_table_xinfo(?, 'main') WHERE hidden != 1 ORDER BY cid`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []editColumn
	for rows.Next() {
		var c editColumn
		if err := rows.Scan(&c.name, &c.decl, &c.generated); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func previewQuery(name string) string {
	return "SELECT * FROM main." + quoteName(name)
}
