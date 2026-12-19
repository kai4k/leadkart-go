package tablehttp

import (
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The limits of an export (ADR 0092).
const (
	// ExportPageSize is the page a walk reads and the rows between two flushes.
	ExportPageSize = 200
	// MaxExportRows is the most rows one file holds.
	MaxExportRows = 100_000
	// MaxXLSXRows is the most rows an XLSX file holds: it is built whole before a byte of it is sent.
	MaxXLSXRows = 50_000
	// ExportSlots is the exports one process runs at once; TenantExportSlots and
	// MemberExportSlots are those of one company and of one member among them.
	ExportSlots       = 4
	TenantExportSlots = 2
	MemberExportSlots = 1
	// ExportStall is the time a client has to take each piece of a file.
	ExportStall = 30 * time.Second
	// ExportDeadline is the time one export has to be read to its end.
	ExportDeadline = 5 * time.Minute
)

// Format is a file format.
type Format string

// The formats. JSON is a file served by [SendFile] only.
const (
	FormatCSV  Format = "csv"
	FormatXLSX Format = "xlsx"
	FormatJSON Format = "json"
)

// Exporter is the one writer of downloaded files: it bounds how many run at once
// and how long each may take.
type Exporter struct {
	log    *slog.Logger
	limits Limits
	caller Caller
	gate   gate
	now    func() time.Time
}

// NewExporter builds an exporter under limits, counting each caller. log hears
// why a file was cut short: by then the response can say nothing.
func NewExporter(log *slog.Logger, limits Limits, caller Caller, now func() time.Time) *Exporter {
	if log == nil || caller == nil || now == nil || limits.Slots < 1 || limits.TenantSlots < 1 || limits.MemberSlots < 1 ||
		limits.Deadline <= 0 || limits.Stall <= 0 {
		panic("tablehttp: NewExporter needs a logger, a caller, a clock, slots, a deadline and a stall time")
	}
	return &Exporter{log: log, limits: limits, caller: caller, gate: gate{tenants: map[tenancy.ID]int{}, members: map[string]int{}}, now: now}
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
