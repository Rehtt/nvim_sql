package main

import "nvim_sql/internal/db"

type columnNode struct {
	table  db.Relation
	column db.Column
}

// Each catalog belongs to the connection whose schema tree it describes.
type schemaCatalog struct {
	conn      db.Conn
	relations []db.Relation
	cache     map[string][]db.Column
	fkCache   map[string][]db.ForeignKey
}

func (s *schemaCatalog) foreignKeys(name string) ([]db.ForeignKey, error) {
	key := s.conn.IdentKey(name)
	if fks, ok := s.fkCache[key]; ok {
		return fks, nil
	}
	fks, err := s.conn.ForeignKeys(name)
	if err == nil {
		s.fkCache[key] = fks
	}
	return fks, err
}

func (s *schemaCatalog) columns(name string) ([]db.Column, error) {
	key := s.conn.IdentKey(name)
	if cols, ok := s.cache[key]; ok {
		return cols, nil
	}
	cols, err := s.conn.Columns(name)
	if err == nil {
		s.cache[key] = cols
	}
	return cols, err
}
