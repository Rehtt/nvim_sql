package main

import (
	"maps"
	"slices"
	"strings"

	ast "github.com/rqlite/sql"

	"github.com/Rehtt/nvim_sql/internal/db"
)

type queryScope struct {
	ctes    cteScope
	visible []completionSource
	target  completionSource
	aliases []db.Column
	// joined ends with the source of the JOIN whose ON clause holds the cursor,
	// preceded by the sources on its left.
	joined []completionSource
}

type completionItem struct {
	label, insert, kind, source, decl string
}

func completeSQL(sql string, cursor int, catalog *schemaCatalog) (wordRange, []completionItem) {
	d := dialectOf(catalog.conn)
	ts, word, ok := completionTokens(d, sql, cursor)
	if !ok {
		return word, nil
	}
	c := sqlCompleter{sql: sql, word: word, catalog: catalog, dialect: d}
	c.query(ts, make(cteScope), nil, nil)
	return word, c.items
}

func (c *sqlCompleter) add(item completionItem, match string) {
	if !strings.HasPrefix(c.key(match), c.key(c.word.prefix)) {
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
		c.add(completionItem{label: s.name, insert: c.ident(s.name), kind: "CTE"}, s.name)
	}
	for _, r := range c.catalog.relations {
		if _, ok := ctes[c.key(r.Name)]; ok {
			continue
		}
		kind := "表"
		if r.Kind == "view" {
			kind = "视图"
		}
		c.add(completionItem{label: r.Name, insert: c.ident(r.Name), kind: kind}, r.Name)
	}
}

func (c *sqlCompleter) columnItems(sources []completionSource, qualified, writable bool) {
	counts := make(map[string]int)
	for _, s := range sources {
		for _, col := range s.columns {
			counts[c.key(col.Name)]++
		}
	}
	for _, s := range sources {
		origin := s.table
		if origin == "" {
			origin = s.name
		}
		for _, col := range s.columns {
			if writable && col.Generated {
				continue
			}
			insert, label := c.ident(col.Name), col.Name
			if !qualified && counts[c.key(col.Name)] > 1 && s.name != "" {
				insert = c.ident(s.name) + "." + insert
				label = s.name + "." + label
			}
			c.add(completionItem{label, insert, "列", origin, col.Decl}, col.Name)
		}
	}
}

func (c *sqlCompleter) expressions(aggregate bool) {
	functions := c.dialect.functions()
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
		c.keywords(c.dialect.statements()...)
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
		q := c.key(before[n-2].name)
		switch before.kind(n - 3) {
		case ast.FROM, ast.JOIN, ast.UPDATE, ast.INTO:
			if q == c.key(c.catalog.conn.Schema()) {
				c.relations(nil)
			}
			return
		}
		for _, s := range scope.visible {
			if c.key(s.name) == q {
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
		c.keywords(c.dialect.insertWords()...)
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
			if prev == ast.ON {
				c.joinConditions(scope.joined)
			}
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
					c.add(completionItem{label: col.Name, insert: c.ident(col.Name), kind: "结果列", decl: col.Decl}, col.Name)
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

// joinConditions suggests ON conditions from foreign keys between the newly
// joined relation and each relation on its left, in either direction.
func (c *sqlCompleter) joinConditions(joined []completionSource) {
	if len(joined) < 2 {
		return
	}
	isTable := func(s completionSource) bool {
		return s.table != "" && slices.ContainsFunc(c.catalog.relations, func(r db.Relation) bool { return r.Name == s.table })
	}
	right := joined[len(joined)-1]
	if !isTable(right) {
		return
	}
	seen := make(map[string]bool)
	emit := func(child, parent completionSource, childFirst bool) {
		fks, _ := c.catalog.foreignKeys(child.table)
		for _, fk := range fks {
			if c.key(fk.RefTable) != c.key(parent.table) {
				continue
			}
			parts := make([]string, len(fk.Columns))
			for i := range fk.Columns {
				l := c.ident(child.name) + "." + c.ident(fk.Columns[i])
				r := c.ident(parent.name) + "." + c.ident(fk.RefColumns[i])
				// The newly joined relation goes first.
				if !childFirst {
					l, r = r, l
				}
				parts[i] = l + " = " + r
			}
			text := strings.Join(parts, " AND ")
			if seen[text] {
				continue
			}
			seen[text] = true
			c.add(completionItem{label: text, insert: text, kind: "外键", source: fk.RefTable}, text)
		}
	}
	for _, left := range joined[:len(joined)-1] {
		if !isTable(left) {
			continue
		}
		emit(right, left, true)
		emit(left, right, false)
	}
}

func wantsExpression(prev ast.Token) bool {
	switch prev {
	case ast.SELECT, ast.WHERE, ast.ON, ast.HAVING, ast.DISTINCT, ast.ALL, ast.BY, ast.LP, ast.COMMA, ast.NOT, ast.RETURNING, ast.LIMIT, ast.EQ, ast.THEN, ast.WHEN:
		return true
	}
	return prev.IsBinaryOp()
}
