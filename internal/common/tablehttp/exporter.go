package tablehttp

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
)

// The limits of an export (ADR 0092).
const (
	// ExportPageSize is the page a walk reads and the rows between two flushes.
	ExportPageSize = 200
	// MaxExportRows is the most rows one file holds.
	MaxExportRows = 100_000
	// MaxXLSXRows is the most rows an XLSX file holds: it is built whole.
	MaxXLSXRows = 50_000
	// MaxPDFRows is the most rows a PDF holds.
	MaxPDFRows = 2_000
)

// Format is a file format.
type Format string

// The formats. JSON is a file written by [WriteFile] only.
const (
	FormatCSV  Format = "csv"
	FormatXLSX Format = "xlsx"
	FormatJSON Format = "json"
	// FormatPDF is a [Report]'s file only.
	FormatPDF Format = "pdf"
)

// Exporter is the one acceptor and writer of files (ADR 0094).
type Exporter struct {
	log   *slog.Logger
	now   func() time.Time
	print Printer
}

// NewExporter builds an exporter; log hears why an ask failed.
func NewExporter(log *slog.Logger, now func() time.Time) *Exporter {
	if log == nil || now == nil {
		panic("tablehttp: NewExporter needs a logger and a clock")
	}
	return &Exporter{log: log, now: now}
}

// Printer prints a report as a PDF under the letterhead of the company of ctx.
type Printer func(ctx context.Context, p reportperiod.Printout) ([]byte, error)

// WithPrinter is a copy of the exporter that can write PDF files.
func (ex *Exporter) WithPrinter(p Printer) *Exporter {
	out := *ex
	out.print = p
	return &out
}

// ParseFormat reads the format of a query; a blank one and one not allowed are
// refused.
func ParseFormat(raw string, allowed ...Format) (Format, *Refusal) {
	if slices.Contains(allowed, Format(raw)) {
		return Format(raw), nil
	}
	names := make([]string, len(allowed))
	for i, f := range allowed {
		names[i] = string(f)
	}
	message := "format is " + strings.Join(names, " or ")
	return "", &Refusal{
		Status: http.StatusBadRequest, Code: CodeInvalidFormat, Message: message,
		Fields: map[string][]string{"format": {message}},
	}
}

// setParam stands in the audit for a value it does not keep.
const setParam = "set"

var (
	codeValue = regexp.MustCompile(`^[a-z0-9_.-]{1,32}$`)
	sortValue = regexp.MustCompile(`^[a-z0-9_]{1,32}(:(asc|desc))?$`)
)

// AuditParams is what the audit keeps of a query: the list's filters and its
// sort. An id, a date or a code is kept; anything else, and every text filter,
// is only "set". "q" and "phone" are text whether the caller names them or not.
func AuditParams(q url.Values, list *listquery.ListSpec, text []string) map[string]string {
	var filters []string
	if list != nil {
		filters = list.Filters
	}
	return AuditFilters(q, filters, text)
}

// AuditFilters is [AuditParams] for a file that is no list, so has no spec: the
// values of filters, and the sort.
func AuditFilters(q url.Values, filters, text []string) map[string]string {
	out := map[string]string{}
	for _, key := range filters {
		values := q[key]
		if len(values) == 0 || (len(values) == 1 && values[0] == "") {
			continue
		}
		out[key] = setParam
		free := key == "q" || key == "phone" || slices.Contains(text, key)
		if !free && len(values) == 1 && keepable(values[0]) {
			out[key] = values[0]
		}
	}
	if raw := q.Get("sort"); raw != "" {
		out["sort"] = setParam
		if sortValue.MatchString(raw) {
			out["sort"] = raw
		}
	}
	return out
}

func keepable(v string) bool {
	if codeValue.MatchString(v) {
		return true
	}
	if id, err := uuid.Parse(v); err == nil && id.String() == v {
		return true
	}
	_, err := time.Parse(time.DateOnly, v)
	return err == nil
}

// Now is the composition root's clock, which stamps a report as it does a file.
func (ex *Exporter) Now() time.Time { return ex.now() }
