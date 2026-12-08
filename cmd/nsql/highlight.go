package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	ast "github.com/rqlite/sql"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// Colors follow DataGrip's New UI dark theme.
var (
	colorKeyword  = tcell.NewHexColor(0xCF8E6D)
	colorString   = tcell.NewHexColor(0x6AAB73)
	colorNumber   = tcell.NewHexColor(0x2AACB8)
	colorComment  = tcell.NewHexColor(0x7A7E85)
	colorFunction = tcell.NewHexColor(0x56A8F5)
	colorBind     = tcell.NewHexColor(0xC77DBB)
)

// sqlSpan is a byte range of the SQL text with its color.
type sqlSpan struct {
	start, end int
	color      tcell.Color
	italic     bool
}

// typeNames are common column types that the keyword table may not know.
var typeNames = map[string]bool{
	"varchar": true, "char": true, "int": true, "integer": true, "bigint": true, "smallint": true,
	"tinyint": true, "numeric": true, "decimal": true, "text": true, "boolean": true, "bool": true,
	"float": true, "double": true, "real": true, "date": true, "time": true, "timestamp": true,
	"datetime": true, "blob": true, "json": true, "jsonb": true, "uuid": true, "serial": true,
}

// highlightSQL colors the tokens of sql. Identifiers and operators get no span.
func highlightSQL(d sqlDialect, sql string) []sqlSpan {
	if !utf8.ValidString(sql) {
		return nil
	}
	var spans []sqlSpan
	ident := -1 // Index of an identifier that becomes a function if "(" follows.
	d.scan(sql, func(k ast.Token, lit string, start, end int) bool {
		span := sqlSpan{start: start, end: end}
		switch {
		case k == ast.COMMENT:
			// A comment between a name and "(" does not break the call.
			span.color = colorComment
			spans = append(spans, span)
			return true
		case k == ast.LP && ident >= 0:
			spans[ident].color, spans[ident].italic = colorFunction, true
		case k == ast.STRING || k == ast.BLOB:
			span.color = colorString
		case k == ast.INTEGER || k == ast.FLOAT:
			span.color = colorNumber
		case k == ast.BIND:
			span.color = colorBind
		case k == ast.TRUE || k == ast.FALSE || k == ast.NULL || k.IsKeyword():
			span.color = colorKeyword
		case k == ast.IDENT && typeNames[strings.ToLower(lit)]:
			span.color = colorKeyword
		case k == ast.IDENT:
			ident = len(spans)
			spans = append(spans, span) // Uncolored until "(" follows.
			return true
		}
		ident = -1
		if span.color != tcell.ColorDefault {
			spans = append(spans, span)
		}
		return true
	})
	out := spans[:0]
	for _, s := range spans {
		if s.color != tcell.ColorDefault {
			out = append(out, s)
		}
	}
	return out
}

// syntaxCell is one colored screen cell, relative to the editor's inner rect.
type syntaxCell struct {
	row, col int
	color    tcell.Color
	italic   bool
}

type syntaxKey struct {
	text          string
	width, offset int
	dialect       db.Dialect
}

// syntaxCache keeps the cells of the last drawn frame, so unchanged frames
// need no cursor probing.
type syntaxCache struct {
	key   syntaxKey
	cells []syntaxCell
	valid bool
}

// drawSyntax colors the editor text after TextArea has drawn it. Screen
// positions come from TextArea's own wrapping through Select and GetCursor,
// then the selection is put back. Selected cells keep their reverse style.
func (w *workbench) drawSyntax(screen tcell.Screen) {
	if w.dialog != nil {
		return
	}
	text := w.input.GetText()
	x, y, width, height := w.input.GetInnerRect()
	if text == "" || width <= 0 || height <= 0 {
		return
	}
	offset, _ := w.input.GetOffset()
	d := dialectOf(w.conn)
	key := syntaxKey{text, width, offset, w.conn.Dialect()}
	if !w.syntax.valid || w.syntax.key != key {
		w.syntax = syntaxCache{key: key, cells: w.probeSyntax(d, text, width, height, offset), valid: true}
	}
	for _, c := range w.syntax.cells {
		if c.row < 0 || c.row >= height || c.col < 0 || c.col >= width {
			continue
		}
		ch, comb, style, _ := screen.GetContent(x+c.col, y+c.row)
		if _, _, attr := style.Decompose(); attr&tcell.AttrReverse != 0 {
			continue
		}
		style = style.Foreground(c.color)
		if c.italic {
			style = style.Italic(true)
		}
		screen.SetContent(x+c.col, y+c.row, ch, comb, style)
	}
}

func (w *workbench) probeSyntax(d sqlDialect, text string, width, height, offset int) []syntaxCell {
	spans := highlightSQL(d, text)
	if len(spans) == 0 {
		return nil
	}
	_, start, end := w.input.GetSelection()
	// Select reports the cursor moving; the completion menu must stay open.
	w.input.SetMovedFunc(nil)
	defer w.input.SetMovedFunc(w.closeCompletion)
	defer w.input.Select(start, end)
	pos := func(p int) (int, int) {
		w.input.Select(p, p)
		row, col, _, _ := w.input.GetCursor()
		return row - offset, col
	}
	var cells []syntaxCell
	for _, s := range spans {
		for a := s.start; a < s.end; {
			b := min(s.end, lineEnd(text, a))
			if b > a {
				r1, c1 := pos(a)
				if r1 >= height {
					return cells // Spans are in text order, so the rest is below the view.
				}
				r2, c2 := pos(b)
				for r := max(r1, 0); r <= min(r2, height-1); r++ {
					left, right := 0, width
					if r == r1 {
						left = c1
					}
					if r == r2 {
						right = min(right, c2)
					}
					for c := left; c < right; c++ {
						cells = append(cells, syntaxCell{r, c, s.color, s.italic})
					}
				}
			}
			a = b + 1
		}
	}
	return cells
}

// coloredSQL returns sql with tview color tags for the highlighted spans.
func coloredSQL(d sqlDialect, sql string) string {
	return coloredSQLFrom(d, sql, 0)
}

// coloredSQLFrom renders the suffix starting at a byte offset, using the
// highlighting of the full statement even when the offset splits a token.
func coloredSQLFrom(d sqlDialect, sql string, start int) string {
	var b strings.Builder
	prev := start
	for _, s := range highlightSQL(d, sql) {
		if s.end <= start {
			continue
		}
		spanStart := max(s.start, start)
		b.WriteString(tview.Escape(sql[prev:spanStart]))
		flags := ""
		if s.italic {
			flags = "i"
		}
		fmt.Fprintf(&b, "[#%06x::%s]%s[-::-]", s.color.Hex(), flags, tview.Escape(sql[spanStart:s.end]))
		prev = s.end
	}
	b.WriteString(tview.Escape(sql[prev:]))
	return b.String()
}
