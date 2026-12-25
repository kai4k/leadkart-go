// gstr3b_http.go — GSTR-3B's outward tables 3.1 and 3.2, on screen and as files.

package ports

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

const (
	gstr3bExportRoute = "POST /api/v1/orders/reports/gstr-3b-returns/export"
	gstr3bExportName  = "GSTR-3B"

	section31 = "3.1"
	section32 = "3.2"
)

var gstr3bFormats = []tablehttp.Format{tablehttp.FormatCSV, tablehttp.FormatXLSX}

// row31Labels are table 3.1's rows as the form words them.
var row31Labels = map[string]string{
	"a": "(a) Outward taxable supplies (other than zero rated, nil rated and exempted)",
	"b": "(b) Outward taxable supplies (zero rated)",
	"c": "(c) Other outward supplies (nil rated, exempted)",
	"d": "(d) Inward supplies (liable to reverse charge)",
	"e": "(e) Non-GST outward supplies",
}

func row31Columns() []tablehttp.Column[query.Row31] {
	type row = query.Row31
	return []tablehttp.Column[row]{
		textColumn("supply", "Nature of supplies", 1, func(v row) string { return row31Labels[v.Key] }),
		moneyColumn("taxable", "Total Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		moneyColumn("igst", "Integrated Tax", 2, func(v row) int64 { return v.IGSTPaise }),
		moneyColumn("cgst", "Central Tax", 2, func(v row) int64 { return v.CGSTPaise }),
		moneyColumn("sgst", "State/UT Tax", 2, func(v row) int64 { return v.SGSTPaise }),
		cessColumn[row](),
	}
}

func row32Columns() []tablehttp.Column[query.Row32] {
	type row = query.Row32
	return []tablehttp.Column[row]{
		textColumn("place_of_supply", "Place Of Supply", 1, func(v row) string { return v.PlaceOfSupply }),
		totalColumn("taxable", "Total Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		totalColumn("igst", "Amount of Integrated Tax", 1, func(v row) int64 { return v.IGSTPaise }),
	}
}

// gstr3bSection reads the section filter; "" is none asked.
func gstr3bSection(q url.Values) (string, bool) {
	s := q.Get("section")
	return s, s == "" || s == section31 || s == section32
}

func refuseSection(w http.ResponseWriter) {
	httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, map[string][]string{"section": {"not_allowed"}})
}

func handleGstr3b(log *slog.Logger, a app.Application, exporter *tablehttp.Exporter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		section, known := gstr3bSection(r.URL.Query())
		if !known {
			refuseSection(w)
			return
		}
		q, ok := gstReturnRequest(w, r, log, a)
		if !ok {
			return
		}
		view, err := a.Queries.Gstr1.Handle(r.Context(), q)
		if err != nil {
			writeGstError(w, log, r, err)
			return
		}
		out := view.Return.Outward3B()
		meta := tablehttp.ReportMeta{Key: "gstr-3b", Title: "GSTR-3B: 3.1 Outward supplies", Period: q.Period.Period, GeneratedAt: exporter.Now().UTC()}
		if section == section32 {
			meta.Title = "GSTR-3B: 3.2 Inter-state supplies to unregistered persons"
			tablehttp.WriteReport(w, meta, row32Columns(), out.Rows32, nil)
			return
		}
		tablehttp.WriteReport(w, meta, row31Columns(), out.Rows31, nil)
	})
}

// handleGstr3bExport records an ask for one file; the export job builds it (ADR 0094).
func handleGstr3bExport(log *slog.Logger, a app.Application, exporter *tablehttp.Exporter, requests tablehttp.Requester) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		params := tablehttp.AuditFilters(q, []string{"from", "to", "section"}, nil)
		note := func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: params})
		}
		format, _ := tablehttp.ParseFormat(q.Get("format"), gstr3bFormats...)
		refused := func() { note(r.Context(), tablehttp.Outcome{Format: format, Refused: true}) }

		section, known := gstr3bSection(q)
		if !known {
			refused()
			refuseSection(w)
			return
		}
		if format == tablehttp.FormatCSV && section == "" {
			refused()
			httpanswer.WriteProblem(w, http.StatusBadRequest, tablehttp.CodeInvalidFormat, "a CSV file holds one section: name it in section")
			return
		}
		ask, ok := gstReturnRequest(w, r, log, a)
		if !ok {
			refused()
			return
		}
		exporter.Accept(w, r, requests, tablehttp.AcceptSpec{
			Route: gstr3bExportRoute, Name: gstr3bExportName, Formats: gstr3bFormats, Note: note,
			// a handful of rows: the probe only refuses a return that cannot be built
			Probe: func(ctx context.Context, _ int) (int, error) {
				if _, err := a.Queries.Gstr1.Handle(ctx, ask); err != nil {
					return 0, gstProbeError(err)
				}
				return 0, nil
			},
		})
	})
}

func buildGstr3bFile(ctx context.Context, exporter *tablehttp.Exporter, a app.Application, format tablehttp.Format, q url.Values, w io.Writer) (tablehttp.Built, error) {
	var none tablehttp.Built
	tid, _, ok := authn.ExportCaller(ctx)
	period, refusal := tablehttp.ParsePeriod(q)
	section, known := gstr3bSection(q)
	if !ok || refusal != nil || !known || (format == tablehttp.FormatCSV && section == "") {
		return none, errors.New("gstr-3b: the ask has no caller, period or section")
	}
	at, err := query.PeriodOf(ctx, tid, period, a.Queries.GetPolicy)
	if err != nil {
		return none, fmt.Errorf("gstr-3b: period: %w", err)
	}
	view, err := a.Queries.Gstr1.Handle(ctx, query.Gstr1Query{TenantID: tid, Period: at})
	if err != nil {
		return none, fmt.Errorf("gstr-3b: %w", err)
	}
	out := view.Return.Outward3B()
	name := "gstr3b-" + view.FP
	var rows int
	switch {
	case format == tablehttp.FormatXLSX:
		rows, err = exporter.WriteBook(ctx, w, func(context.Context, int) ([]tablehttp.BookSheet, error) {
			return []tablehttp.BookSheet{bookSheet(section31, row31Columns(), out.Rows31), bookSheet(section32, row32Columns(), out.Rows32)}, nil
		})
	case section == section32:
		name += "-" + section
		rows, err = writeRows(ctx, w, row32Columns(), out.Rows32)
	default:
		name += "-" + section
		rows, err = writeRows(ctx, w, row31Columns(), out.Rows31)
	}
	if err != nil {
		return none, fmt.Errorf("gstr-3b: write: %w", err)
	}
	return tablehttp.Built{FileName: name + "." + string(format), ContentType: tablehttp.ContentType(format), Rows: rows}, nil
}

// writeRows writes rows already in hand as a list's CSV.
func writeRows[T any](ctx context.Context, w io.Writer, cols []tablehttp.Column[T], rows []T) (int, error) { // arch-test:bare-any-generic — T is a section's row; it is only handed to the columns.
	return tablehttp.WriteList(ctx, w, tablehttp.FormatCSV, tablehttp.Export[T]{Columns: cols},
		func(_ context.Context, yield func(T) bool) error {
			slices.Values(rows)(yield)
			return nil
		})
}
