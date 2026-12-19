package tablehttp

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/csvsafe"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// The refusal codes of an export.
const (
	CodeExportTooLarge = "export_too_large"
	CodeExportBusy     = "export_busy"
)

// CodeExportAborted is the audit code of a file cut short after its headers
// left; no response carries it.
const CodeExportAborted = "export_aborted"

// retryAfterSeconds is when a busy export is worth asking for again.
const retryAfterSeconds = "5"

// Probe counts what an export would hold, reading no further than limit.
type Probe func(ctx context.Context, limit int) (int, error)

// Note is told how every export ended, once.
type Note func(ctx context.Context, o Outcome)

// Outcome is how one export ended.
type Outcome struct {
	Format  Format
	Rows    int
	Params  map[string]string
	Refused bool
	Aborted bool
}

// Walk yields a list's rows in its order until they end or yield answers false.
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

// download is one file: how it is named and typed, and what writes it.
type download struct {
	format      Format
	name        string
	contentType string
	params      map[string]string
	// write writes the file and answers the rows it wrote, on failure too.
	write func(ctx context.Context, w io.Writer, flush func()) (int, error)
}

// send answers d: a slot, the count probe, the deadline, the headers, then the
// bytes. Every refusal comes before the headers; a failure after them aborts the
// connection, so a cut file never looks whole.
func (ex *Exporter) send(w http.ResponseWriter, r *http.Request, d download, probe Probe, note Note) {
	o := Outcome{Format: d.format, Params: d.params}
	refuse := func(ref *Refusal) {
		o.Refused = true
		note(r.Context(), o)
		ref.Write(w)
	}
	if !ex.slots.TryAcquire(1) {
		w.Header().Set("Retry-After", retryAfterSeconds)
		refuse(&Refusal{Status: http.StatusTooManyRequests, Code: CodeExportBusy, Message: "too many exports are running, try again shortly"})
		return
	}
	defer ex.slots.Release(1)
	ctx, cancel := context.WithTimeout(r.Context(), ex.deadline)
	defer cancel()
	n, err := probe(ctx, MaxExportRows+1)
	if err != nil {
		ex.log.ErrorContext(ctx, "export: count probe", "err", err, "path", r.URL.Path)
		o.Refused = true
		note(r.Context(), o)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if n > MaxExportRows {
		refuse(&Refusal{
			Status: http.StatusUnprocessableEntity, Code: CodeExportTooLarge, MaxRows: MaxExportRows,
			Message: fmt.Sprintf("the file would hold more than %d rows; narrow the filters", MaxExportRows),
		})
		return
	}
	ex.stream(ctx, w, r, d, o, note)
}

func (ex *Exporter) stream(ctx context.Context, w http.ResponseWriter, r *http.Request, d download, o Outcome, note Note) {
	rc := http.NewResponseController(w)
	// The socket deadline is wall-clock time, never the injected business clock.
	// A writer without deadlines (a test recorder) still gets the file.
	if err := rc.SetWriteDeadline(time.Now().Add(ex.deadline)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		ex.log.ErrorContext(ctx, "export: write deadline", "err", err)
	}
	h := w.Header()
	h.Set("Content-Type", d.contentType)
	h.Set("Content-Disposition", `attachment; filename="`+d.name+`"`)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	// A failed flush is a gone client: the next write reports it.
	flush := func() { _ = rc.Flush() }
	flush()

	var err error
	done := false
	defer func() {
		if done && err == nil {
			note(r.Context(), o)
			return
		}
		o.Aborted = true
		note(r.Context(), o)
		if p := recover(); p != nil {
			ex.log.ErrorContext(ctx, "export: panic", "panic", p, "stack", string(debug.Stack()), "path", r.URL.Path)
		} else {
			ex.log.ErrorContext(ctx, "export: aborted", "err", err, "rows", o.Rows, "path", r.URL.Path)
		}
		panic(http.ErrAbortHandler)
	}()
	o.Rows, err = d.write(ctx, w, flush)
	done = true
}

// Run answers the export of a list as CSV or XLSX, a page at a time.
func Run[T any](ex *Exporter, w http.ResponseWriter, r *http.Request, spec Export[T], probe Probe, walk Walk[T], offsetMinutes int, note Note) { // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the columns.
	q := r.URL.Query()
	params := AuditParams(q, spec.List, spec.TextParams)
	format, refusal := ParseFormat(q.Get("format"), FormatCSV, FormatXLSX)
	if refusal != nil {
		note(r.Context(), Outcome{Params: params, Refused: true})
		refusal.Write(w)
		return
	}
	meta := make([]ColumnMeta, len(spec.Columns))
	for i, c := range spec.Columns {
		meta[i] = c.ColumnMeta
	}
	// rows walks at most MaxExportRows into add and counts what add took.
	rows := func(ctx context.Context, add func([]Cell) error) (int, error) {
		n := 0
		var addErr error
		err := walk(ctx, func(row T) bool {
			if n == MaxExportRows {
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
	d := download{format: format, params: params, name: ex.fileName(spec.Stem, format, offsetMinutes), contentType: contentTypes[format]}
	if format == FormatXLSX {
		d.write = func(ctx context.Context, w io.Writer, _ func()) (int, error) {
			n := 0
			err := writeBook(w, []sheet{{name: spec.Sheet, columns: meta, totals: spec.Totals, rows: func(add func([]Cell) error) (err error) {
				n, err = rows(ctx, add)
				return err
			}}})
			return n, err
		}
	} else {
		d.write = func(ctx context.Context, w io.Writer, flush func()) (int, error) {
			return writeCSV(w, flush, meta, func(add func([]Cell) error) (int, error) { return rows(ctx, add) })
		}
	}
	ex.send(w, r, d, probe, note)
}

// utf8BOM makes Excel read a CSV as UTF-8.
const utf8BOM = "\uFEFF"

func writeCSV(w io.Writer, flush func(), columns []ColumnMeta, rows func(add func([]Cell) error) (int, error)) (int, error) {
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
	written := 0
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
		if written++; written%ExportPageSize == 0 {
			out.Flush()
			flush()
			return out.Error()
		}
		return nil
	})
	out.Flush()
	if err := errors.Join(err, out.Error()); err != nil {
		return n, fmt.Errorf("tablehttp: write csv: %w", err)
	}
	flush()
	return n, nil
}

var contentTypes = map[Format]string{
	FormatCSV:  "text/csv; charset=utf-8",
	FormatXLSX: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	FormatJSON: "application/json; charset=utf-8",
}

// fileName is <stem>-<business day>.<format>.
func (ex *Exporter) fileName(stem string, format Format, offsetMinutes int) string {
	return stem + "-" + expiry.BusinessDay(ex.now(), offsetMinutes).Format(time.DateOnly) + "." + string(format)
}
