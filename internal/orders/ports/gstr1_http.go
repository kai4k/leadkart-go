// gstr1_http.go — GSTR-1 on screen: each section under the offline tool's column names.

package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

const (
	errCodeGSTINMismatch           = "gstin_mismatch"
	errCodeCompanyNotGSTRegistered = "company_not_gst_registered"
)

// gstReturnRequest parses a return's period on the company's clock. A return is company wide: no lead scope.
func gstReturnRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.Gstr1Query, bool) {
	var none query.Gstr1Query
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	period, refusal := tablehttp.ParsePeriod(r.URL.Query())
	if refusal != nil {
		refusal.Write(w)
		return none, false
	}
	at, err := query.PeriodOf(r.Context(), tid, period, a.Queries.GetPolicy)
	if err != nil {
		internal(w, log, r, "gst return: period", err)
		return none, false
	}
	return query.Gstr1Query{TenantID: tid, Period: at}, true
}

// writeGstError answers a return query's error.
func writeGstError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	if errors.Is(err, query.ErrGSTSourceTooLarge) {
		(&tablehttp.Refusal{
			Status: http.StatusUnprocessableEntity, Code: tablehttp.CodeReportTooLarge,
			Message: "too many lines for one return; ask for a shorter period", MaxRows: reportperiod.MaxGSTSourceRows,
		}).Write(w)
		return
	}
	var refusal *tablehttp.Refusal
	if errors.As(exportRefusal(err), &refusal) {
		refusal.Write(w)
		return
	}
	internal(w, log, r, "gst return", err)
}

func handleGstr1(log *slog.Logger, a app.Application, exporter *tablehttp.Exporter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		section := query.SectionSummary
		if raw := r.URL.Query().Get("section"); raw != "" {
			s, ok := query.ParseGstr1Section(raw)
			if !ok {
				httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, map[string][]string{"section": {"not_allowed"}})
				return
			}
			section = s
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
		gstr1Screen(log, exporter, section, view.Return).ServeHTTP(w, r)
	})
}

var gstr1SectionTitles = map[query.Gstr1Section]string{
	query.SectionSummary: "Summary", query.SectionB2B: "B2B", query.SectionB2CL: "B2C (large)", query.SectionB2CS: "B2C (small)",
	query.SectionCDNR: "Credit notes (registered)", query.SectionCDNUR: "Credit notes (unregistered)", query.SectionNil: "Nil rated and exempt",
	query.SectionHSNB2B: "HSN summary (B2B)", query.SectionHSNB2C: "HSN summary (B2C)", query.SectionDocs: "Documents issued",
}

func gstr1Screen(log *slog.Logger, exporter *tablehttp.Exporter, section query.Gstr1Section, g query.Gstr1) http.Handler {
	title := "GSTR-1: " + gstr1SectionTitles[section]
	switch section {
	case query.SectionB2B:
		return returnScreen(log, exporter, gstr1Spec, title, b2bColumns(), g.B2B)
	case query.SectionB2CL:
		return returnScreen(log, exporter, gstr1Spec, title, b2clColumns(), g.B2CL)
	case query.SectionB2CS:
		return returnScreen(log, exporter, gstr1Spec, title, b2csColumns(), g.B2CS)
	case query.SectionCDNR:
		return returnScreen(log, exporter, gstr1Spec, title, cdnrColumns(), g.CDNR)
	case query.SectionCDNUR:
		return returnScreen(log, exporter, gstr1Spec, title, cdnurColumns(), g.CDNUR)
	case query.SectionNil:
		return returnScreen(log, exporter, gstr1Spec, title, nilColumns(), g.Nil)
	case query.SectionHSNB2B:
		return returnScreen(log, exporter, gstr1Spec, title, hsnColumns(), g.HSNB2B)
	case query.SectionHSNB2C:
		return returnScreen(log, exporter, gstr1Spec, title, hsnColumns(), g.HSNB2C)
	case query.SectionDocs:
		return returnScreen(log, exporter, gstr1Spec, title, docColumns(), g.Docs)
	case query.SectionSummary:
	}
	return returnScreen(log, exporter, gstr1Spec, title, summaryColumns(), g.Summary)
}

// returnScreen answers one table of a return, already read, on the report contract v1.
func returnScreen[T any](log *slog.Logger, exporter *tablehttp.Exporter, spec *listquery.ListSpec, title string, cols []tablehttp.Column[T], rows []T) http.Handler { // arch-test:bare-any-generic — T is a section's row; it is only handed to the columns.
	return tablehttp.Report[T, struct{}]{
		ListExport: tablehttp.ListExport[T, struct{}]{
			Stem: strings.TrimPrefix(spec.Key, "reports."), Name: title, Spec: spec,
			Columns: func(int) []tablehttp.Column[T] { return cols },
			Request: func(http.ResponseWriter, *http.Request) (struct{}, bool) { return struct{}{}, true },
		},
		Rows: func(context.Context, struct{}) ([]T, error) { return rows, nil },
		Fail: func(w http.ResponseWriter, r *http.Request, err error) { internal(w, log, r, "gst return", err) },
	}.Screen(exporter)
}

func textColumn[T any](key, label string, priority int, value func(T) string) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is only handed to value.
	return exportColumn(key, label, tablehttp.KindText, priority, func(v T) tablehttp.Cell { return tablehttp.Text(value(v)) })
}

// fixedColumn states the value the offline tool wants and LeadKart never varies.
func fixedColumn[T any](key, label, value string) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is ignored.
	return textColumn(key, label, 3, func(T) string { return value })
}

func dayColumn[T any](key, label string, value func(T) time.Time) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is only handed to value.
	return exportColumn(key, label, tablehttp.KindDate, 1, func(v T) tablehttp.Cell { return tablehttp.Date(value(v)) })
}

func moneyColumn[T any](key, label string, priority int, value func(T) int64) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is only handed to value.
	return exportColumn(key, label, tablehttp.KindMoney, priority, func(v T) tablehttp.Cell { return tablehttp.Money(value(v)) })
}

func totalColumn[T any](key, label string, priority int, value func(T) int64) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is only handed to value.
	c := moneyColumn(key, label, priority, value)
	c.Total = true
	return c
}

func rateColumn[T any](value func(T) int) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is only handed to value.
	return exportColumn("rate", "Rate", tablehttp.KindRate, 1, func(v T) tablehttp.Cell { return tablehttp.Rate(value(v)) })
}

func countColumn[T any](key, label string, value func(T) int64) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is only handed to value.
	return exportColumn(key, label, tablehttp.KindQuantity, 2, func(v T) tablehttp.Cell { return tablehttp.Quantity(value(v)) })
}

// cessColumn is 0: medicines carry no compensation cess.
func cessColumn[T any]() tablehttp.Column[T] { // arch-test:bare-any-generic — T is a section's row; it is ignored.
	return moneyColumn("cess", "Cess Amount", 3, func(T) int64 { return 0 })
}

const applicableRateLabel = "Applicable % of Tax Rate"

func b2bColumns() []tablehttp.Column[query.B2BRow] {
	type row = query.B2BRow
	return []tablehttp.Column[row]{
		textColumn("gstin", "GSTIN/UIN of Recipient", 1, func(v row) string { return v.GSTIN }),
		textColumn("name", "Receiver Name", 2, func(v row) string { return v.Name }),
		textColumn("number", "Invoice Number", 1, func(v row) string { return v.Number }),
		dayColumn("date", "Invoice date", func(v row) time.Time { return v.Day }),
		moneyColumn("invoice_value", "Invoice Value", 2, func(v row) int64 { return v.InvoiceValuePaise }),
		textColumn("place_of_supply", "Place Of Supply", 3, func(v row) string { return v.PlaceOfSupply }),
		fixedColumn[row]("reverse_charge", "Reverse Charge", "N"),
		fixedColumn[row]("applicable_rate", applicableRateLabel, ""),
		fixedColumn[row]("invoice_type", "Invoice Type", "Regular B2B"),
		fixedColumn[row]("ecommerce_gstin", "E-Commerce GSTIN", ""),
		rateColumn(func(v row) int { return v.RateBps }),
		totalColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		cessColumn[row](),
	}
}

func b2clColumns() []tablehttp.Column[query.B2CLRow] {
	type row = query.B2CLRow
	return []tablehttp.Column[row]{
		textColumn("number", "Invoice Number", 1, func(v row) string { return v.Number }),
		dayColumn("date", "Invoice date", func(v row) time.Time { return v.Day }),
		moneyColumn("invoice_value", "Invoice Value", 2, func(v row) int64 { return v.InvoiceValuePaise }),
		textColumn("place_of_supply", "Place Of Supply", 2, func(v row) string { return v.PlaceOfSupply }),
		fixedColumn[row]("applicable_rate", applicableRateLabel, ""),
		rateColumn(func(v row) int { return v.RateBps }),
		totalColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		cessColumn[row](),
		fixedColumn[row]("ecommerce_gstin", "E-Commerce GSTIN", ""),
	}
}

func b2csColumns() []tablehttp.Column[query.B2CSRow] {
	type row = query.B2CSRow
	return []tablehttp.Column[row]{
		fixedColumn[row]("type", "Type", "OE"),
		textColumn("place_of_supply", "Place Of Supply", 1, func(v row) string { return v.PlaceOfSupply }),
		rateColumn(func(v row) int { return v.RateBps }),
		fixedColumn[row]("applicable_rate", applicableRateLabel, ""),
		totalColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		cessColumn[row](),
		fixedColumn[row]("ecommerce_gstin", "E-Commerce GSTIN", ""),
	}
}

func cdnrColumns() []tablehttp.Column[query.CreditNoteRow] {
	type row = query.CreditNoteRow
	return []tablehttp.Column[row]{
		textColumn("gstin", "GSTIN/UIN of Recipient", 1, func(v row) string { return v.GSTIN }),
		textColumn("name", "Receiver Name", 2, func(v row) string { return v.Name }),
		textColumn("number", "Note Number", 1, func(v row) string { return v.Number }),
		dayColumn("date", "Note Date", func(v row) time.Time { return v.Day }),
		textColumn("note_type", "Note Type", 3, func(v row) string { return noteType(v.Debit) }),
		textColumn("place_of_supply", "Place Of Supply", 3, func(v row) string { return v.PlaceOfSupply }),
		fixedColumn[row]("reverse_charge", "Reverse Charge", "N"),
		fixedColumn[row]("supply_type", "Note Supply Type", "Regular B2B"),
		moneyColumn("note_value", "Note Value", 2, func(v row) int64 { return v.NoteValuePaise }),
		fixedColumn[row]("applicable_rate", applicableRateLabel, ""),
		rateColumn(func(v row) int { return v.RateBps }),
		totalColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		cessColumn[row](),
	}
}

func cdnurColumns() []tablehttp.Column[query.UnregisteredNoteRow] {
	type row = query.UnregisteredNoteRow
	return []tablehttp.Column[row]{
		fixedColumn[row]("ur_type", "UR Type", "B2CL"),
		textColumn("number", "Note Number", 1, func(v row) string { return v.Number }),
		dayColumn("date", "Note Date", func(v row) time.Time { return v.Day }),
		textColumn("note_type", "Note Type", 3, func(v row) string { return noteType(v.Debit) }),
		textColumn("place_of_supply", "Place Of Supply", 2, func(v row) string { return v.PlaceOfSupply }),
		moneyColumn("note_value", "Note Value", 2, func(v row) int64 { return v.NoteValuePaise }),
		fixedColumn[row]("applicable_rate", applicableRateLabel, ""),
		rateColumn(func(v row) int { return v.RateBps }),
		totalColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		cessColumn[row](),
	}
}

// nilDescription names a nil-rated supply type as table 8 does.
func nilDescription(r query.NilRow) string {
	where, whom := "Intra-State", "unregistered"
	if r.InterState {
		where = "Inter-State"
	}
	if r.Registered {
		whom = "registered"
	}
	return where + " supplies to " + whom + " persons"
}

func nilColumns() []tablehttp.Column[query.NilRow] {
	type row = query.NilRow
	zero := func(row) int64 { return 0 }
	return []tablehttp.Column[row]{
		textColumn("description", "Description", 1, nilDescription),
		totalColumn("nil_rated", "Nil Rated Supplies", 1, func(v row) int64 { return v.NilPaise }),
		moneyColumn("exempted", "Exempted (other than nil rated/non GST supply)", 3, zero),
		moneyColumn("non_gst", "Non-GST Supplies", 3, zero),
	}
}

func hsnColumns() []tablehttp.Column[query.HSNRow] {
	type row = query.HSNRow
	return []tablehttp.Column[row]{
		textColumn("hsn", "HSN", 1, func(v row) string { return v.HSN }),
		textColumn("uqc", "UQC", 3, func(v row) string { return v.UQC }),
		countColumn("quantity", "Total Quantity", func(v row) int64 { return v.Quantity }),
		totalColumn("value", "Total Value", 2, func(v row) int64 { return v.ValuePaise }),
		rateColumn(func(v row) int { return v.RateBps }),
		totalColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		totalColumn("igst", "Integrated Tax Amount", 3, func(v row) int64 { return v.IGSTPaise }),
		totalColumn("cgst", "Central Tax Amount", 3, func(v row) int64 { return v.CGSTPaise }),
		totalColumn("sgst", "State/UT Tax Amount", 3, func(v row) int64 { return v.SGSTPaise }),
		cessColumn[row](),
	}
}

func docColumns() []tablehttp.Column[query.DocRow] {
	type row = query.DocRow
	return []tablehttp.Column[row]{
		textColumn("nature", "Nature of Document", 1, func(v row) string { return v.Nature }),
		textColumn("from", "Sr. No. From", 2, func(v row) string { return v.From }),
		textColumn("to", "Sr. No. To", 2, func(v row) string { return v.To }),
		countColumn("total", "Total Number", func(v row) int64 { return v.Total }),
		countColumn("cancelled", "Cancelled", func(v row) int64 { return v.Cancelled }),
		countColumn("net", "Net Issued", func(v row) int64 { return v.Net }),
	}
}

// summaryColumns has no totals: the sections overlap (HSN repeats every supply).
func summaryColumns() []tablehttp.Column[query.SummaryRow] {
	type row = query.SummaryRow
	return []tablehttp.Column[row]{
		textColumn("section", "Section", 1, func(v row) string { return gstr1SectionTitles[v.Section] }),
		countColumn("documents", "Documents", func(v row) int64 { return v.Documents }),
		moneyColumn("taxable", "Taxable Value", 1, func(v row) int64 { return v.TaxablePaise }),
		moneyColumn("igst", "Integrated Tax Amount", 3, func(v row) int64 { return v.IGSTPaise }),
		moneyColumn("cgst", "Central Tax Amount", 3, func(v row) int64 { return v.CGSTPaise }),
		moneyColumn("sgst", "State/UT Tax Amount", 3, func(v row) int64 { return v.SGSTPaise }),
	}
}
