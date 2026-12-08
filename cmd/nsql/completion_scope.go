package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	ast "github.com/rqlite/sql"

	"github.com/Rehtt/nvim_sql/internal/db"
)

type completionSource struct {
	name, table string // Visible qualifier and underlying relation.
	columns     []db.Column
	merged      map[string]bool // USING/NATURAL columns omitted from an unqualified star.
}

type cteScope map[string]*commonTable

type commonTable struct {
	completionSource
	body    sqlTokens
	scope   cteScope
	outer   []completionSource
	started bool
}

// Bind all CTE names before following references. A recursive reference sees
// the declared columns or the columns already inferred from its first core.
func (c *sqlCompleter) resolve(cte *commonTable) {
	if cte.started {
		return
	}
	cte.started = true
	c.query(cte.body, cte.scope, cte.outer, &cte.completionSource)
}

type sqlCompleter struct {
	sql     string
	catalog *schemaCatalog
	dialect sqlDialect
	word    wordRange
	items   []completionItem
}

// Analyze each SELECT core in its own scope. The first core supplies the
// output names of a compound SELECT, including the seed of a recursive CTE.
func (c *sqlCompleter) query(ts sqlTokens, ctes cteScope, outer []completionSource, self *completionSource) []db.Column {
	if ts.kind(0) == ast.WITH {
		ctes = maps.Clone(ctes)
		var active *commonTable
		i := 1
		if ts.kind(i) == ast.RECURSIVE {
			i++
		}
		for i < len(ts) && ts[i].identifier() {
			cte := &commonTable{completionSource: completionSource{name: ts[i].name}, scope: ctes, outer: outer}
			i++
			if ts.kind(i) == ast.LP {
				for _, id := range ts[i].group {
					if id.identifier() || id.kind.IsKeyword() {
						cte.columns = append(cte.columns, db.Column{Name: id.name})
					}
				}
				i++
			}
			if ts.kind(i) != ast.AS {
				break
			}
			i++
			if ts.kind(i) == ast.NOT {
				i++
			}
			if ts.kind(i) == ast.MATERIALIZED {
				i++
			}
			if ts.kind(i) != ast.LP {
				break
			}
			cte.body = ts[i].group
			ctes[c.key(cte.name)] = cte
			if ts[i].active {
				active = cte
			}
			i++
			if ts.kind(i) != ast.COMMA {
				break
			}
			i++
		}
		if active != nil {
			c.resolve(active)
			return nil
		}
		ts = ts[i:]
	}
	var output []db.Column
	first := true
	for i := 0; ; i++ {
		k := ts.kind(i)
		if k != ast.EOF && k != ast.UNION && k != ast.INTERSECT && k != ast.EXCEPT {
			continue
		}
		cols := c.core(ts[:i], ctes, outer)
		if first {
			output = cols
			if self != nil {
				if len(self.columns) == 0 {
					self.columns = c.derivedColumns(cols)
				} else {
					for j := range self.columns {
						if j < len(cols) {
							self.columns[j].Decl = cols[j].Decl
						}
					}
				}
			}
			first = false
		}
		if k == ast.EOF {
			return output
		}
		i++
		if ts.kind(i) == ast.ALL {
			i++
		}
		ts = ts[i:]
		i = -1
	}
}

func (c *sqlCompleter) source(ts sqlTokens, ctes cteScope, outer []completionSource) (s completionSource, used int) {
	if len(ts) == 0 {
		return s, 0
	}
	i := 1
	if ts[0].kind == ast.LP {
		s.columns = c.derivedColumns(c.query(ts[0].group, ctes, outer, nil))
	} else {
		if !ts[0].identifier() && !ts[0].kind.IsKeyword() {
			return s, 0
		}
		name := ts[0].name
		main := false
		if ts.kind(1) == ast.DOT {
			if len(ts) < 3 || !ts[2].identifier() && !ts[2].kind.IsKeyword() {
				return s, 0
			}
			if c.key(name) != c.key(c.catalog.conn.Schema()) {
				return s, 3
			}
			name, main, i = ts[2].name, true, 3
		}
		if ref, ok := ctes[c.key(name)]; ok && !main {
			c.resolve(ref)
			s = ref.completionSource
		} else {
			s.name, s.table = name, name
			if idx := slices.IndexFunc(c.catalog.relations, func(r db.Relation) bool { return c.key(r.Name) == c.key(name) }); idx >= 0 {
				s.table = c.catalog.relations[idx].Name
				s.columns, _ = c.catalog.columns(s.table)
			}
		}
	}
	if ts.kind(i) == ast.AS && i+1 < len(ts) {
		i++
		if ts[i].identifier() || ts[i].kind.IsKeyword() {
			s.name = ts[i].name
			i++
		}
	} else if i < len(ts) && ts[i].identifier() {
		s.name = ts[i].name
		i++
	}
	return s, i
}

func (c *sqlCompleter) core(ts sqlTokens, ctes cteScope, outer []completionSource) []db.Column {
	var local []completionSource
	var target completionSource
	var projection sqlTokens
	inFrom := false
	activeSource := false
	type joinSite struct{ at, source int } // JOIN token and the index of its source in local.
	var joins []joinSite
	for i := 0; i < len(ts); i++ {
		switch ts[i].kind {
		case ast.SELECT:
			if ts.kind(0) == ast.INSERT || ts.kind(0) == ast.REPLACE {
				// INSERT ... SELECT has its own input relations.
				local = nil
			}
			end := i + 1
			for end < len(ts) && !endsProjection(ts[end].kind) {
				end++
			}
			projection = ts[i+1 : end]
			i = end - 1
			continue
		case ast.FROM, ast.JOIN:
			inFrom = true
		case ast.COMMA:
			if !inFrom {
				continue
			}
		case ast.INTO, ast.UPDATE:
			// UPDATE OR <conflict-action> table ...
			if ts.kind(i+1) == ast.OR && i+2 < len(ts) {
				i += 2
			}
		case ast.WHERE, ast.SET, ast.ORDER, ast.GROUP, ast.HAVING, ast.LIMIT, ast.RETURNING:
			inFrom = false
			continue
		default:
			continue
		}
		start := i + 1
		s, n := c.source(ts[start:], ctes, outer)
		if n == 0 {
			continue
		}
		if ts[start].active && ts[start].kind == ast.LP {
			activeSource = true
		}
		if ts[i].kind == ast.JOIN {
			j := i - 1
			for j >= 0 && slices.Contains([]ast.Token{ast.LEFT, ast.RIGHT, ast.OUTER, ast.INNER, ast.FULL, ast.CROSS}, ts[j].kind) {
				j--
			}
			switch {
			case ts.kind(j) == ast.NATURAL:
				s.merged = make(map[string]bool)
				for _, previous := range local {
					for _, col := range previous.columns {
						s.merged[c.key(col.Name)] = true
					}
				}
			case ts.kind(start+n) == ast.USING && ts.kind(start+n+1) == ast.LP:
				s.merged = make(map[string]bool)
				for _, col := range ts[start+n+1].group {
					s.merged[c.key(col.name)] = true
				}
			}
			joins = append(joins, joinSite{i, len(local)})
		}
		local = append(local, s)
		if len(local) == 1 && target.name == "" {
			target = s
		}
		i += n
	}

	visible := slices.Clone(local)
	shadowed := make(map[string]bool)
	for _, s := range local {
		shadowed[c.key(s.name)] = true
	}
	for _, s := range outer {
		if !shadowed[c.key(s.name)] {
			visible = append(visible, s)
		}
	}
	out, aliases := c.projection(projection, local, visible)
	if ts.kind(0) == ast.VALUES && ts.kind(1) == ast.LP {
		n := 1
		for _, t := range ts[1].group {
			if t.kind == ast.COMMA {
				n++
			}
		}
		for i := 1; i <= n; i++ {
			out = append(out, db.Column{Name: fmt.Sprintf("column%d", i)})
		}
	}
	if !activeSource {
		scope := queryScope{ctes: ctes, visible: visible, target: target, aliases: aliases}
		// The ON clause at the cursor belongs to the nearest JOIN on its left.
		if k := slices.IndexFunc(ts, func(t sqlToken) bool { return t.active }); k >= 0 {
			for _, j := range joins {
				if j.at < k {
					scope.joined = local[:j.source+1]
				}
			}
		}
		c.atCursor(ts, nil, scope)
	}
	return out
}

func endsProjection(k ast.Token) bool {
	switch k {
	case ast.FROM, ast.WHERE, ast.GROUP, ast.HAVING, ast.WINDOW, ast.ORDER, ast.LIMIT:
		return true
	}
	return false
}

// Parse individual result columns so an unfinished neighbor does not discard
// a valid alias. Only expand wildcards against the sources of this query core.
func (c *sqlCompleter) projection(ts sqlTokens, local, visible []completionSource) (cols, aliases []db.Column) {
	if ts.kind(0) == ast.DISTINCT || ts.kind(0) == ast.ALL {
		ts = ts[1:]
	}
	for len(ts) > 0 {
		i := slices.IndexFunc(ts, func(t sqlToken) bool { return t.kind == ast.COMMA })
		if i < 0 {
			i = len(ts)
		}
		field := ts[:i]
		ts = ts[min(i+1, len(ts)):]
		if len(field) == 0 {
			continue
		}
		raw := c.sql[field[0].start:field[len(field)-1].end]
		result, ok := c.dialect.resultColumn(raw)
		if !ok {
			continue
		}
		var col db.Column
		var qualifier string
		if result.qualifier != "" {
			qualifier = c.key(result.qualifier)
		}
		col.Name = result.name
		star := result.star
		if star {
			for _, s := range local {
				if qualifier != "" && c.key(s.name) != qualifier {
					continue
				}
				for _, col := range s.columns {
					if qualifier != "" || !s.merged[c.key(col.Name)] {
						cols = append(cols, col)
					}
				}
			}
			continue
		}
		if col.Name != "" {
			for _, s := range visible {
				if qualifier != "" && c.key(s.name) != qualifier {
					continue
				}
				idx := slices.IndexFunc(s.columns, func(v db.Column) bool { return c.key(v.Name) == c.key(col.Name) })
				if idx >= 0 {
					col = s.columns[idx]
					break
				}
			}
		} else {
			col.Name = raw
		}
		if result.alias != "" {
			col.Name = result.alias
			aliases = append(aliases, col)
		}
		cols = append(cols, col)
	}
	return cols, aliases
}

// SQLite disambiguates repeated output names when a SELECT becomes a relation.
func (c *sqlCompleter) derivedColumns(cols []db.Column) []db.Column {
	if !c.dialect.dedupDerived() {
		return cols
	}
	used := make(map[string]bool, len(cols))
	for i, col := range cols {
		name := col.Name
		for n := 1; used[c.key(name)]; n++ {
			base := col.Name
			if k := strings.LastIndexByte(base, ':'); k >= 0 && ast.IsInteger(base[k+1:]) && k+1 < len(base) {
				base = base[:k]
			}
			name = fmt.Sprintf("%s:%d", base, n)
		}
		cols[i].Name = name
		used[c.key(name)] = true
	}
	return cols
}
