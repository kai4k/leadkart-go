package tablehttp

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net"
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

const (
	codeMethodNotAllowed = "method_not_allowed"
	codeUnauthenticated  = "unauthenticated"
)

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
// An implementation reads one page of [ExportPageSize], closes the rows, then
// yields them: yield waits on the client, so no database connection, cursor or
// transaction is held across it.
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

// writeFunc writes the file and answers the rows it wrote, on failure too.
type writeFunc func(ctx context.Context, w io.Writer, flush func() error) (int, error)

// download is one file: how it is named and typed, and what prepares it.
type download struct {
	format      Format
	name        string
	contentType string
	params      map[string]string
	// prepare runs inside the slot, under the deadline and before the headers: it
	// counts or loads the rows and refuses what the format cannot hold.
	prepare func(ctx context.Context) (writeFunc, *Refusal, error)
	// fail answers an error of prepare; nil is a 500.
	fail func(w http.ResponseWriter, r *http.Request, err error)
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

// send answers d: a slot, the deadline, what prepare reads, the headers, then
// the bytes. Every refusal comes before the headers; a failure after them aborts
// the connection, so a cut file never looks whole.
func (ex *Exporter) send(w http.ResponseWriter, r *http.Request, d download, note Note) {
	o := Outcome{Format: d.format, Params: d.params}
	refused := func() {
		o.Refused = true
		note(r.Context(), o)
	}
	refuse := func(ref *Refusal) {
		refused()
		ref.Write(w)
	}
	// a HEAD would read and build the whole file only to drop it
	if r.Method == http.MethodHead {
		w.Header().Set("Allow", http.MethodGet)
		refuse(&Refusal{Status: http.StatusMethodNotAllowed, Code: codeMethodNotAllowed, Message: "a file is read with GET"})
		return
	}
	tenantID, memberID, ok := ex.caller(r.Context())
	if !ok {
		refuse(&Refusal{Status: http.StatusUnauthorized, Code: codeUnauthenticated, Message: "sign in to download"})
		return
	}
	leave, full := ex.gate.enter(ex.limits, tenantID, memberID)
	if leave == nil {
		w.Header().Set("Retry-After", retryAfterSeconds)
		refuse(&Refusal{Status: http.StatusTooManyRequests, Code: CodeExportBusy, Message: full})
		return
	}
	defer leave()
	// one instant for the context and the socket
	end := time.Now().Add(ex.limits.Deadline)
	ctx, cancel := context.WithDeadline(r.Context(), end)
	defer cancel()
	// now, not at the headers: a refusal after a long prepare is written past the
	// server's write timeout too. A closed connection has nobody to tell.
	if err := http.NewResponseController(w).SetWriteDeadline(end); err != nil && !errors.Is(err, net.ErrClosed) {
		ex.log.WarnContext(ctx, "export: no write deadline, a stalled client holds its slot", "err", err)
	}
	write, refusal, err := d.prepare(ctx)
	switch {
	case err != nil:
		refused()
		if d.fail != nil {
			d.fail(w, r, err)
			return
		}
		ex.log.ErrorContext(ctx, "export: prepare", "err", err, "path", r.URL.Path)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, "internal_error", "internal server error")
	case refusal != nil:
		refuse(refusal)
	default:
		ex.stream(ctx, w, r, end, d, write, o, note)
	}
}

func (ex *Exporter) stream(ctx context.Context, w http.ResponseWriter, r *http.Request, end time.Time, d download, write writeFunc, o Outcome, note Note) {
	out := &paced{w: w, rc: http.NewResponseController(w), stall: ex.limits.Stall, end: end, log: ex.log}
	fileHeaders(w, d.name, d.contentType)
	w.WriteHeader(http.StatusOK)
	// a gone client fails the next write too
	_ = out.flush()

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
	o.Rows, err = write(ctx, out, out.flush)
	done = true
}

// errExportGrew cuts a file whose list outgrew its cap while it was walked.
var errExportGrew = errors.New("tablehttp: the list grew past the row cap during the export")

// maxRows is the row cap of a format.
func maxRows(f Format) int {
	if f == FormatXLSX {
		return MaxXLSXRows
	}
	return MaxExportRows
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
	rowCap := maxRows(format)
	// rows walks at most rowCap into add and counts what add took.
	rows := func(ctx context.Context, add func([]Cell) error) (int, error) {
		n := 0
		var addErr error
		err := walk(ctx, func(row T) bool {
			if n == rowCap {
				// the list grew after the probe: a file that ends here would look whole
				addErr = errExportGrew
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
	var write writeFunc
	if format == FormatXLSX {
		write = func(ctx context.Context, w io.Writer, flush func() error) (int, error) {
			n := 0
			err := writeBook(w, []sheet{{name: spec.Sheet, columns: meta, totals: spec.Totals, rows: func(add func([]Cell) error) (err error) {
				n, err = rows(ctx, add)
				return err
			}}})
			if err != nil {
				return n, err
			}
			return n, flush()
		}
	} else {
		write = func(ctx context.Context, w io.Writer, flush func() error) (int, error) {
			return writeCSV(w, flush, meta, func(add func([]Cell) error) (int, error) { return rows(ctx, add) })
		}
	}
	ex.send(w, r, download{
		format: format, params: params, name: ex.fileName(spec.Stem, format, offsetMinutes), contentType: contentTypes[format],
		prepare: func(ctx context.Context) (writeFunc, *Refusal, error) {
			n, err := probe(ctx, rowCap+1)
			switch {
			case err != nil:
				return nil, nil, fmt.Errorf("tablehttp: count probe: %w", err)
			case n > rowCap:
				return nil, tooLarge(format, "download CSV or narrow the filters"), nil
			}
			return write, nil, nil
		},
	}, note)
}

// utf8BOM makes Excel read a CSV as UTF-8.
const utf8BOM = "\uFEFF"

func writeCSV(w io.Writer, flush func() error, columns []ColumnMeta, rows func(add func([]Cell) error) (int, error)) (int, error) {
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
			return errors.Join(out.Error(), flush())
		}
		return nil
	})
	out.Flush()
	if err := errors.Join(err, out.Error()); err != nil {
		return n, fmt.Errorf("tablehttp: write csv: %w", err)
	}
	if err := flush(); err != nil {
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
}

// fileName is <stem>-<business day>.<format>.
func (ex *Exporter) fileName(stem string, format Format, offsetMinutes int) string {
	return stem + "-" + expiry.BusinessDay(ex.now(), offsetMinutes).Format(time.DateOnly) + "." + string(format)
}
