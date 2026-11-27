package main

import (
	"maps"
	"slices"
	"strings"

	ast "github.com/rqlite/sql"
)

type queryScope struct {
	ctes    cteScope
	visible []completionSource
	target  completionSource
	aliases []editColumn
}

type completionItem struct {
	label, insert, kind, source, decl string
}

func completeSQL(sql string, cursor int, catalog *schemaCatalog) (wordRange, []completionItem) {
	ts, word, ok := completionTokens(sql, cursor)
	if !ok {
		return word, nil
	}
	c := sqlCompleter{sql: sql, word: word, catalog: catalog}
	c.query(ts, make(cteScope), nil, nil)
	return word, c.items
}

func (c *sqlCompleter) add(item completionItem, match string) {
	if !strings.HasPrefix(identifierKey(match), identifierKey(c.word.prefix)) {
		return
	}
	c.items = append(c.items, item)
}

func (c *sqlCompleter) keywords(words ...string) {
	for _, w := range words {
		c.add(completionItem{label: w, insert: w, kind: "关键字"}, w)
	}
}

func (c *sqlCompleter) relations(ctes cteScope) {
	for _, k := range slices.Sorted(maps.Keys(ctes)) {
		s := ctes[k]
		c.add(completionItem{label: s.name, insert: completionName(s.name), kind: "CTE"}, s.name)
	}
	for _, r := range c.catalog.relations {
		if _, ok := ctes[identifierKey(r.name)]; ok {
			continue
		}
		kind := "表"
		if r.kind == "view" {
			kind = "视图"
		}
		c.add(completionItem{label: r.name, insert: completionName(r.name), kind: kind}, r.name)
	}
}

func (c *sqlCompleter) columnItems(sources []completionSource, qualified, writable bool) {
	counts := make(map[string]int)
	for _, s := range sources {
		for _, col := range s.columns {
			counts[identifierKey(col.name)]++
		}
	}
	for _, s := range sources {
		origin := s.table
		if origin == "" {
			origin = s.name
		}
		for _, col := range s.columns {
			if writable && col.generated {
				continue
			}
			insert, label := completionName(col.name), col.name
			if !qualified && counts[identifierKey(col.name)] > 1 && s.name != "" {
				insert = completionName(s.name) + "." + insert
				label = s.name + "." + label
			}
			c.add(completionItem{label, insert, "列", origin, col.decl}, col.name)
		}
	}
}

func (c *sqlCompleter) expressions(aggregate bool) {
	functions := []string{"COALESCE", "LENGTH", "LOWER", "UPPER", "ABS"}
	if aggregate {
		functions = append([]string{"COUNT", "SUM", "AVG", "MIN", "MAX"}, functions...)
	}
	for _, f := range functions {
		c.add(completionItem{label: f, insert: f + "(", kind: "函数"}, f)
	}
	c.keywords("NULL", "CASE", "CAST", "TRUE", "FALSE", "CURRENT_TIMESTAMP", "CURRENT_DATE", "CURRENT_TIME")
}

func (c *sqlCompleter) atCursor(ts, before sqlTokens, scope queryScope) {
	for i, t := range ts {
		if !t.active {
			continue
		}
		for _, prev := range ts[:i] {
			// A group to the left of the cursor is a finished expression.
			if prev.kind == ast.LP {
				prev.kind = ast.RP
			}
			before = append(before, prev)
		}
		if t.kind == ast.SPACE {
			c.suggest(before, scope)
		} else {
			switch t.group.kind(0) {
			case ast.SELECT, ast.WITH, ast.VALUES:
				c.query(t.group, scope.ctes, scope.visible, nil)
			default:
				c.atCursor(t.group, append(before, t), scope)
			}
		}
		return
	}
}

func (c *sqlCompleter) suggest(before sqlTokens, scope queryScope) {
	n := len(before)
	prev := before.kind(n - 1)
	if n == 0 {
		c.keywords("SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER", "DROP", "BEGIN", "COMMIT", "ROLLBACK", "PRAGMA", "VALUES")
		return
	}
	clause := ast.EOF
	inGroup := false
	for _, t := range before {
		switch t.kind {
		case ast.LP:
			inGroup = true
		case ast.COMMA:
			if !inGroup && clause == ast.ON {
				clause = ast.FROM
			}
		case ast.SELECT, ast.FROM, ast.JOIN, ast.WHERE, ast.ON, ast.ORDER, ast.GROUP, ast.HAVING, ast.INTO, ast.UPDATE, ast.SET, ast.VALUES, ast.RETURNING, ast.LIMIT:
			clause = t.kind
		}
	}
	if prev == ast.DOT && n >= 2 {
		q := identifierKey(before[n-2].name)
		switch before.kind(n - 3) {
		case ast.FROM, ast.JOIN, ast.UPDATE, ast.INTO:
			if q == "main" {
				c.relations(nil)
			}
			return
		}
		for _, s := range scope.visible {
			if identifierKey(s.name) == q {
				c.columnItems([]completionSource{s}, true, false)
				break
			}
		}
		return
	}
	switch prev {
	case ast.FROM, ast.JOIN, ast.INTO, ast.UPDATE:
		c.relations(scope.ctes)
		return
	case ast.INSERT, ast.REPLACE:
		c.keywords("INTO", "OR")
		return
	case ast.DELETE:
		c.keywords("FROM")
		return
	case ast.GROUP, ast.ORDER:
		c.keywords("BY")
		return
	}
	switch clause {
	case ast.INTO:
		if prev == ast.LP || prev == ast.COMMA {
			c.columnItems([]completionSource{scope.target}, false, true)
		} else {
			c.keywords("VALUES", "SELECT", "DEFAULT VALUES")
		}
	case ast.UPDATE:
		c.keywords("SET")
	case ast.SET:
		if prev == ast.SET || prev == ast.COMMA && !inGroup {
			c.columnItems([]completionSource{scope.target}, false, true)
		} else if wantsExpression(prev) {
			c.columnItems(scope.visible, false, false)
			c.expressions(false)
		} else {
			c.keywords("WHERE", "RETURNING", "FROM")
		}
	case ast.VALUES:
		if prev == ast.LP || prev == ast.COMMA || prev.IsBinaryOp() {
			c.expressions(false)
		} else {
			c.keywords("RETURNING")
		}
	case ast.FROM, ast.JOIN:
		if prev == ast.COMMA {
			c.relations(scope.ctes)
		} else {
			if clause == ast.JOIN {
				c.keywords("ON", "USING")
			}
			c.keywords("WHERE", "JOIN", "LEFT JOIN", "INNER JOIN", "GROUP BY", "ORDER BY", "LIMIT")
		}
	case ast.SELECT, ast.WHERE, ast.HAVING, ast.ON, ast.ORDER, ast.GROUP, ast.RETURNING, ast.LIMIT:
		if prev == ast.STAR {
			switch before.kind(n - 2) {
			case ast.SELECT, ast.DOT, ast.DISTINCT, ast.ALL, ast.COMMA:
				c.keywords("FROM")
				return
			}
		}
		if wantsExpression(prev) {
			if prev == ast.LP {
				c.keywords("SELECT")
			}
			if clause == ast.SELECT && !inGroup && (prev == ast.SELECT || prev == ast.COMMA || prev == ast.DISTINCT) {
				c.keywords("*")
				if prev == ast.SELECT {
					c.keywords("DISTINCT")
				}
			}
			if clause == ast.ORDER {
				for _, col := range scope.aliases {
					c.add(completionItem{label: col.name, insert: completionName(col.name), kind: "结果列", decl: col.decl}, col.name)
				}
			}
			c.columnItems(scope.visible, false, false)
			c.expressions(clause == ast.SELECT || clause == ast.HAVING || clause == ast.ORDER)
			if clause == ast.WHERE || clause == ast.ON {
				c.keywords("EXISTS", "NOT")
			}
		} else {
			switch clause {
			case ast.SELECT:
				c.keywords("FROM", "AS")
			case ast.ORDER:
				c.keywords("ASC", "DESC", "LIMIT")
				return
			case ast.ON:
				c.keywords("JOIN", "WHERE")
			}
			c.keywords("AND", "OR", "IS", "IN", "LIKE", "GROUP BY", "ORDER BY", "LIMIT")
		}
	}
}

func wantsExpression(prev ast.Token) bool {
	switch prev {
	case ast.SELECT, ast.WHERE, ast.ON, ast.HAVING, ast.DISTINCT, ast.ALL, ast.BY, ast.LP, ast.COMMA, ast.NOT, ast.RETURNING, ast.LIMIT, ast.EQ, ast.THEN, ast.WHEN:
		return true
	}
	return prev.IsBinaryOp()
}
