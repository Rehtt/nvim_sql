package main

import (
	"strings"
	"unicode/utf8"

	ast "github.com/rqlite/sql"
)

// Parenthesized groups are single tokens at the enclosing query level. The
// cursor is an empty SPACE token, including inside an unfinished group.
type sqlToken struct {
	kind       ast.Token
	name       string
	start, end int
	group      sqlTokens
	active     bool
}
type sqlTokens []sqlToken

func (ts sqlTokens) kind(i int) ast.Token {
	if i < 0 || i >= len(ts) {
		return ast.EOF
	}
	return ts[i].kind
}

func (t sqlToken) identifier() bool {
	return t.kind == ast.IDENT || t.kind == ast.QIDENT || t.kind == ast.BIDENT
}

type wordRange struct {
	start, end int
	prefix     string
}

// The scanner counts runes and decodes delimiters. TextArea edits use byte
// offsets in the original SQL, including doubled quotes.
func completionTokens(d sqlDialect, sql string, cursor int) (sqlTokens, wordRange, bool) {
	word := wordRange{start: cursor, end: cursor}
	if cursor < 0 || cursor > len(sql) || !utf8.ValidString(sql) {
		return nil, word, false
	}
	var tokens sqlTokens
	marked := false
	mark := func() {
		tokens = append(tokens, sqlToken{kind: ast.SPACE, active: true, start: word.start, end: word.end})
		marked = true
	}
	ok := true
	scanner := d.scan
	scanner(sql, func(k ast.Token, lit string, start, end int) bool {
		open := sql[start]
		quoted := open == '`' || open == '[' || open == '"' && !d.dqString()
		if k == ast.SEMI {
			if cursor <= start {
				return false
			}
			tokens = tokens[:0]
			return true
		}
		in := start < cursor && cursor <= end
		if in {
			switch k {
			case ast.COMMENT:
				if cursor < end || strings.HasPrefix(lit, "--") || strings.HasPrefix(lit, "#") || len(lit) < 4 || !strings.HasSuffix(lit, "*/") {
					ok = false
				}
			case ast.STRING, ast.BLOB, ast.BIND:
				if cursor < end {
					ok = false
				}
			case ast.ILLEGAL:
				if open == '\'' || open == '$' || open == '"' && d.dqString() || strings.Contains(lit[:min(len(lit), 3)], "'") {
					ok = false
				}
			}
			if !ok {
				return false
			}
		}
		t := sqlToken{kind: k, name: lit, start: start, end: end}
		isWord := t.identifier() || k.IsKeyword() || k == ast.TRUE || k == ast.FALSE || k == ast.NULL || quoted
		if !marked && isWord && (in || start == cursor && t.identifier()) {
			prefix := sql[start:cursor]
			if quoted && len(prefix) > 0 {
				prefix = prefix[1:]
				if cursor == end && k != ast.ILLEGAL {
					prefix = strings.TrimSuffix(prefix, sql[end-1:end])
				}
				if open != '[' {
					prefix = strings.ReplaceAll(prefix, strings.Repeat(string(open), 2), string(open))
				}
			}
			word = wordRange{start, end, prefix}
			mark()
			return true
		}
		if !marked && start >= cursor {
			mark()
		}
		if k != ast.COMMENT {
			tokens = append(tokens, t)
		}
		return true
	})
	if !ok {
		return nil, word, false
	}
	if !marked {
		mark()
	}

	// An unmatched opening paren extends to the end of the current statement.
	var groups []sqlTokens
	var level sqlTokens
	for _, t := range tokens {
		switch {
		case t.kind == ast.LP:
			groups = append(groups, append(level, t))
			level = nil
		case t.kind == ast.RP && len(groups) > 0:
			level = closeGroup(groups[len(groups)-1], level, t.end)
			groups = groups[:len(groups)-1]
		default:
			level = append(level, t)
		}
	}
	for i := len(groups) - 1; i >= 0; i-- {
		level = closeGroup(groups[i], level, tokens[len(tokens)-1].end)
	}
	return level, word, true
}

// scanSQL reports each token with its byte range in valid UTF-8 sql until
// yield returns false. The scanner counts runes and decodes delimiters, so the
// end includes quotes, doubled quotes and unterminated literals.
func scanSQL(sql string, yield func(k ast.Token, lit string, start, end int) bool) {
	bytePos, runePos := 0, 0
	scanner := ast.NewScanner(strings.NewReader(sql))
	for {
		pos, k, lit := scanner.Scan()
		if k == ast.EOF {
			return
		}
		for runePos < pos.Offset {
			_, size := utf8.DecodeRuneInString(sql[bytePos:])
			bytePos += size
			runePos++
		}
		start := bytePos
		end := start + len(lit)
		open := sql[start]
		switch k {
		case ast.QIDENT, ast.BIDENT, ast.STRING:
			end += 2
			if open != '[' {
				end += strings.Count(lit, string(open))
			}
		case ast.BLOB:
			end += 3
		case ast.ILLEGAL:
			if open == '"' || open == '`' || open == '[' || open == '\'' {
				end = len(sql)
			}
		}
		if !yield(k, lit, start, end) {
			return
		}
	}
}

func closeGroup(parent, child sqlTokens, end int) sqlTokens {
	t := &parent[len(parent)-1]
	t.group, t.end = child, end
	for _, inner := range child {
		if inner.active {
			t.active = true
			break
		}
	}
	return parent
}

// ident quotes a name only when it is not a plain identifier.
func (c *sqlCompleter) ident(name string) string {
	if c.dialect.plainIdent(name) {
		return name
	}
	return c.catalog.conn.QuoteIdent(name)
}

func (c *sqlCompleter) key(name string) string { return c.catalog.conn.IdentKey(name) }
