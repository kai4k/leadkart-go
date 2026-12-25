package tablehttp

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/csvsafe"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// CodeExportTooLarge refuses an export of more rows than its file holds.
const CodeExportTooLarge = "export_too_large"

// Probe counts what an export would hold, reading no further than limit.
type Probe func(ctx context.Context, limit int) (int, error)

// Note is told how every ask ended, once.
type Note func(ctx context.Context, o Outcome)

// Outcome is how one ask ended.
type Outcome struct {
	Format  Format
	Rows    int
	Params  map[string]string
	Refused bool
}

// Walk yields a list's rows in its order until they end or yield answers false.
// An implementation reads one page of [ExportPageSize], closes the rows, then
// yields them, so no database connection, cursor or transaction is held across
// yield.
type Walk[T any] func(ctx context.Context, yield func(T) bool) error // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the columns.

// Export describes the file of a list.
type Export[T any] struct { // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the columns.
	// Stem starts the file name; Sheet names the XLSX sheet.
	Stem, Sheet string
	List        *listquery.ListSpec
	Columns     []Column[T]
	// TextParams are the list's free-text filters, which the audit never keeps.
	TextParams []string
	// Totals closes the XLSX sheet with a Total row.
	Totals bool
}

// tooLarge refuses more rows than a file of the format holds.
func tooLarge(f Format, hint string) *Refusal {
	rowCap := maxRows(f)
	message := fmt.Sprintf("the file would hold more than %d rows; narrow the filters", rowCap)
	if f == FormatXLSX {
		message = fmt.Sprintf("an XLSX file holds at most %d rows; %s", rowCap, hint)
	}
	return &Refusal{Status: http.StatusUnprocessableEntity, Code: CodeExportTooLarge, MaxRows: rowCap, Message: message}
}

// errOverCap fails a file with more rows than its format holds: one that ends early would look whole.
var errOverCap = errors.New("tablehttp: more rows than the file holds")

// maxRows is the row cap of a format.
func maxRows(f Format) int {
	switch f {
	case FormatXLSX:
		return MaxXLSXRows
	case FormatPDF:
		return MaxPDFRows
	}
	return MaxExportRows
}

// WriteList writes a list's file to w as CSV or XLSX, a page at a time, and answers the rows written.
func WriteList[T any](ctx context.Context, w io.Writer, format Format, spec Export[T], walk Walk[T]) (int, error) { // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the columns.
	meta := make([]ColumnMeta, len(spec.Columns))
	for i, c := range spec.Columns {
		meta[i] = c.ColumnMeta
	}
	rowCap := maxRows(format)
	// rows walks at most rowCap into add and counts what add took.
	rows := func(add func([]Cell) error) (int, error) {
		n := 0
		var addErr error
		err := walk(ctx, func(row T) bool {
			if n == rowCap {
				addErr = errOverCap
				return false
			}
			cells := make([]Cell, len(spec.Columns))
			for i, c := range spec.Columns {
				cells[i] = c.Value(row)
			}
			if addErr = add(cells); addErr != nil {
				return false
			}
			n++
			return true
		})
		return n, errors.Join(addErr, err)
	}
	if format != FormatXLSX {
		return writeCSV(w, meta, rows)
	}
	n := 0
	err := writeBook(w, []sheet{{name: spec.Sheet, columns: meta, totals: spec.Totals, rows: func(add func([]Cell) error) (err error) {
		n, err = rows(add)
		return err
	}}})
	return n, err
}

// utf8BOM makes Excel read a CSV as UTF-8.
const utf8BOM = "\uFEFF"

func writeCSV(w io.Writer, columns []ColumnMeta, rows func(add func([]Cell) error) (int, error)) (int, error) {
	if _, err := io.WriteString(w, utf8BOM); err != nil {
		return 0, fmt.Errorf("tablehttp: write csv: %w", err)
	}
	out := csv.NewWriter(w)
	out.UseCRLF = true
	labels := make([]string, len(columns))
	for i, c := range columns {
		labels[i] = c.Label
	}
	if err := out.Write(csvsafe.Row(labels...)); err != nil {
		return 0, fmt.Errorf("tablehttp: write csv: %w", err)
	}
	n, err := rows(func(cells []Cell) error {
		record := make([]string, len(cells))
		for i, c := range cells {
			record[i] = c.CSV()
			// only a text can open a formula: a negative amount stays a number
			if c.kind == KindText {
				record[i] = csvsafe.Cell(record[i])
			}
		}
		if err := out.Write(record); err != nil {
			return err
		}
		return nil
	})
	out.Flush()
	if err := errors.Join(err, out.Error()); err != nil {
		return n, fmt.Errorf("tablehttp: write csv: %w", err)
	}
	return n, nil
}

func fileHeaders(w http.ResponseWriter, name, contentType string) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("Cache-Control", "no-store")
}

var contentTypes = map[Format]string{
	FormatCSV:  "text/csv; charset=utf-8",
	FormatXLSX: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	FormatJSON: "application/json; charset=utf-8",
	FormatPDF:  "application/pdf",
}

// FileName is <stem>-<business day>.<format>.
func (ex *Exporter) FileName(stem string, format Format, offsetMinutes int) string {
	return stem + "-" + expiry.BusinessDay(ex.now(), offsetMinutes).Format(time.DateOnly) + "." + string(format)
}
