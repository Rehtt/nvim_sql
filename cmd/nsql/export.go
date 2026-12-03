package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/xuri/excelize/v2"
)

var exportFormats = []struct{ name, ext string }{
	{"CSV", ".csv"}, {"JSON", ".json"}, {"INSERT 语句", ".sql"}, {"XLSX", ".xlsx"},
}

const (
	exportCSV = iota
	exportJSON
	exportInsert
	exportXLSX
)

// Excel allows 1,048,576 rows per sheet and 32,767 characters per cell.
const (
	xlsxMaxRows  = 1 << 20
	xlsxMaxChars = 32767
)

// exportData is a whole result set. Row values are nil, string, []byte, int64
// or float64.
type exportData struct {
	columns []string
	rows    [][]any
	table   string
	query   string              // The SQL that produced the rows.
	quote   func(string) string // Quotes an identifier.
	literal func(any) string    // Renders a value as a SQL literal.
}

// exportValue maps driver values outside the usual five types to text.
func exportValue(v any) any {
	switch x := v.(type) {
	case nil, string, []byte, int64, float64:
		return v
	case time.Time:
		return x.Format(time.RFC3339Nano)
	}
	return cellText(v)
}

// plainText is a cell as text. NULL is empty and a BLOB is X'…'.
func plainText(v any) string {
	if v == nil {
		return ""
	}
	return cellText(v)
}

func writeCSV(ctx context.Context, out io.Writer, d exportData) error {
	cw := csv.NewWriter(out)
	if err := cw.Write(d.columns); err != nil {
		return err
	}
	record := make([]string, len(d.columns))
	for _, row := range d.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for i, v := range row {
			record[i] = plainText(v)
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func jsonValue(v any) ([]byte, error) {
	switch x := v.(type) {
	case []byte:
		v = cellText(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			v = strconv.FormatFloat(x, 'g', -1, 64)
		}
	}
	return json.Marshal(v)
}

// writeJSON writes an array of objects whose keys follow the column order.
func writeJSON(ctx context.Context, out io.Writer, d exportData) error {
	bw := bufio.NewWriter(out)
	bw.WriteString("[")
	for i, row := range d.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i > 0 {
			bw.WriteString(",")
		}
		bw.WriteString("\n  {")
		for j, v := range row {
			key, err := json.Marshal(d.columns[j])
			if err != nil {
				return err
			}
			val, err := jsonValue(v)
			if err != nil {
				return err
			}
			if j > 0 {
				bw.WriteString(", ")
			}
			bw.Write(key)
			bw.WriteString(": ")
			bw.Write(val)
		}
		bw.WriteString("}")
	}
	if len(d.rows) > 0 {
		bw.WriteString("\n")
	}
	bw.WriteString("]\n")
	return bw.Flush()
}

func (d exportData) insertSQL(row []any) string {
	names := make([]string, len(d.columns))
	for i, c := range d.columns {
		names[i] = d.quote(c)
	}
	values := make([]string, len(row))
	for i, v := range row {
		values[i] = d.literal(v)
	}
	return "INSERT INTO " + d.quote(d.table) + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ");"
}

func writeInserts(ctx context.Context, out io.Writer, d exportData) error {
	bw := bufio.NewWriter(out)
	for _, row := range d.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		bw.WriteString(d.insertSQL(row))
		bw.WriteString("\n")
	}
	return bw.Flush()
}

func checkXLSX(ctx context.Context, d exportData) error {
	if len(d.rows)+1 > xlsxMaxRows {
		return fmt.Errorf("行数超过 Excel 上限 %d，请改用 CSV 或 JSON", xlsxMaxRows-1)
	}
	check := func(s string) error {
		if utf8.RuneCountInString(s) > xlsxMaxChars {
			return fmt.Errorf("单元格超过 Excel 的 %d 字符上限，请改用 CSV 或 JSON", xlsxMaxChars)
		}
		return nil
	}
	for _, row := range d.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, v := range row {
			if err := check(plainText(v)); err != nil {
				return err
			}
		}
	}
	return check(d.query)
}

// xlsxValue is a cell value. NULL stays empty, numbers stay numbers (Excel
// keeps 15 significant digits, so larger integers become text), and anything
// else is text.
func xlsxValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case int64:
		if x > -1e15 && x < 1e15 {
			return x
		}
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return strconv.FormatFloat(x, 'g', -1, 64)
		}
		return x
	}
	return cellText(v)
}

// writeXLSX writes the data to the first sheet and the query that produced it
// to cell A1 of the second.
func writeXLSX(ctx context.Context, out io.Writer, d exportData) error {
	if err := checkXLSX(ctx, d); err != nil {
		return err
	}
	x := excelize.NewFile()
	defer x.Close()
	const data, stmts = "数据", "导出语句"
	if err := x.SetSheetName("Sheet1", data); err != nil {
		return err
	}
	if _, err := x.NewSheet(stmts); err != nil {
		return err
	}
	bold, err := x.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return err
	}
	sw, err := x.NewStreamWriter(data)
	if err != nil {
		return err
	}
	header := make([]any, len(d.columns))
	for i, c := range d.columns {
		header[i] = excelize.Cell{StyleID: bold, Value: c}
	}
	if err := sw.SetRow("A1", header); err != nil {
		return err
	}
	for i, row := range d.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		cells := make([]any, len(row))
		for j, v := range row {
			cells[j] = xlsxValue(v)
		}
		ref, _ := excelize.CoordinatesToCellName(1, i+2)
		if err := sw.SetRow(ref, cells); err != nil {
			return err
		}
	}
	if err := sw.Flush(); err != nil {
		return err
	}
	if err := x.SetCellStr(stmts, "A1", d.query); err != nil {
		return err
	}
	x.SetActiveSheet(0)
	return x.Write(out)
}

// exportFile writes the data in the given format to a new file. An existing
// file is never overwritten, and a failed export leaves no partial file.
func exportFile(ctx context.Context, path string, format int, d exportData) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("文件已存在，请换一个路径")
		}
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
		}
	}()
	write := []func(context.Context, io.Writer, exportData) error{exportCSV: writeCSV, exportJSON: writeJSON, exportInsert: writeInserts, exportXLSX: writeXLSX}[format]
	if err := write(ctx, exportWriter{ctx, f}, d); err != nil {
		return err
	}
	return ctx.Err()
}

// exportDir is where relative export paths start.
func (w *workbench) exportDir() string {
	if w.configFile != "" {
		return filepath.Dir(w.configFile)
	}
	dir, _ := os.Getwd()
	return dir
}

func (w *workbench) exportData(ctx context.Context, table string) (exportData, historyEntry, error) {
	r := w.result
	var entry historyEntry
	if r.previewSQL != "" {
		start := time.Now()
		full, err := startQuery(ctx, w.conn, r.previewSQL)
		if err == nil {
			full.edit = nil // 导出只需要结果字段。
			err = full.readAll(ctx)
		}
		entry = newHistoryEntry(r.previewSQL, start, err)
		if err != nil {
			return exportData{}, entry, err
		}
		r = full
	} else if err := r.readAll(ctx); err != nil {
		return exportData{}, entry, err
	}
	d := exportData{columns: r.columns, table: table, query: r.query, quote: w.conn.QuoteIdent, literal: localLiteral}
	if editor := w.rowEditor(); editor != nil {
		d.literal = editor.Literal
	}
	d.rows = make([][]any, len(r.data))
	for i, row := range r.data {
		if err := ctx.Err(); err != nil {
			return exportData{}, entry, err
		}
		d.rows[i] = make([]any, len(row))
		for j, v := range row {
			d.rows[i][j] = exportValue(v)
		}
	}
	return d, entry, nil
}

// localLiteral is used when the driver cannot render literals itself.
func localLiteral(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case []byte:
		return fmt.Sprintf("X'%X'", x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return "'" + strings.ReplaceAll(fmt.Sprint(v), "'", "''") + "'"
}

// exportForm asks for the format, path and table name, then exports the whole
// result, reading the rest of the cursor first. Pending row drafts are not
// included.
func (w *workbench) exportForm() {
	r := w.result
	table := "exported"
	if r.edit != nil {
		table = r.edit.Table.Name
	}
	format := exportCSV
	path := tview.NewInputField().SetLabel("路径").SetText("result.csv")
	name := tview.NewInputField().SetLabel("表名").SetText(table)
	f := tview.NewForm()
	names := make([]string, len(exportFormats))
	for i, x := range exportFormats {
		names[i] = x.name
	}
	f.AddDropDown("格式", names, format, func(_ string, i int) {
		format = i
		text := path.GetText()
		for _, x := range exportFormats {
			if base, ok := strings.CutSuffix(text, x.ext); ok {
				path.SetText(base + exportFormats[i].ext)
				break
			}
		}
		name.SetDisabled(i != exportInsert)
	})
	f.AddFormItem(path).AddFormItem(name)
	export := func() {
		target := strings.TrimSpace(path.GetText())
		if target == "" {
			w.dialog.status.SetText("请输入路径")
			return
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(w.exportDir(), target)
		}
		table := strings.TrimSpace(name.GetText())
		if table == "" && format == exportInsert {
			w.dialog.status.SetText("请输入表名")
			return
		}
		selected := format
		w.operate("导出 "+exportFormats[selected].name+" 中", func(ctx context.Context) func() {
			d, entry, err := w.exportData(ctx, table)
			if err == nil {
				err = exportFile(ctx, target, selected, d)
			}
			return func() {
				w.addHistory(entry)
				if r.previewSQL == "" && r.rows == nil {
					w.drawPage()
				}
				if err != nil {
					w.status(operationError("导出失败：", err))
					return
				}
				w.back()
				w.flash(fmt.Sprintf("已导出 %d 行到 %s", len(d.rows), displayText(target)))
			}
		})
	}
	f.AddButton("导出", export)
	configureForm(w.app, f)
	f.SetFocus(1) // Start on the path so Enter exports.
	w.openDialog("导出结果", f, "Enter 导出  Tab 切换  Esc 取消  相对路径以配置文件所在目录为准，已有文件不覆盖", 72, 12)
	for _, field := range []*tview.InputField{path, name} {
		field.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
			if ev.Key() == tcell.KeyEnter {
				export()
				return nil
			}
			return ev
		})
	}
}

type exportWriter struct {
	ctx context.Context
	out io.Writer
}

func (w exportWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(data)
}
