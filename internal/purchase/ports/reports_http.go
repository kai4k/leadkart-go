// reports_http.go — the purchase reports on the report contract (ADR 0092) and their files.

package ports

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

const (
	purchaseRegisterExportRoute = "POST /api/v1/purchase/reports/purchase-registers/export"
	purchaseLinesExportRoute    = "POST /api/v1/purchase/reports/purchase-lines/export"
	itcSummaryExportRoute       = "POST /api/v1/purchase/reports/itc-summaries/export"
	itcSummaryExportName        = "ITC summary"
	msmeExportRoute             = "POST /api/v1/purchase/reports/msme-outstandings/export"
)

var itcSummaryFormats = []tablehttp.Format{tablehttp.FormatCSV, tablehttp.FormatXLSX}

// purchaseRegisterRequest parses the register's filters; the export replays it.
func (s server) purchaseRegisterRequest(w http.ResponseWriter, r *http.Request) (query.PurchaseRegisterQuery, bool) {
	var none query.PurchaseRegisterQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	q := r.URL.Query()
	period, refusal := tablehttp.ParsePeriod(q)
	if refusal != nil {
		refusal.Write(w)
		return none, false
	}
	out := query.PurchaseRegisterQuery{TenantID: tid, Period: period}
	bad := map[string][]string{}
	refuse := func(key string) { bad[key] = []string{"not_allowed"} }
	if v := q.Get("supplier_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			refuse("supplier_id")
		}
		out.SupplierID = id.String()
	}
	switch out.Kind = q.Get("kind"); out.Kind {
	case "", query.RegisterBill, query.RegisterDebitNote:
	default:
		refuse("kind")
	}
	switch v := q.Get("itc"); v {
	case "":
	case "eligible", "ineligible":
		eligible := v == "eligible"
		out.ITC = &eligible
	default:
		refuse("itc")
	}
	if v := q.Get("rate_bps"); v != "" {
		rate, err := strconv.Atoi(v)
		if err != nil || !commercepolicy.IsGSTSlab(rate) {
			refuse("rate_bps")
		}
		out.RateBps = &rate
	}
	if v := q.Get("cursor"); v != "" {
		var ok bool
		if out.After.At, out.After.ID, out.After.RateBps, ok = parsePosition(v); !ok {
			refuse("cursor")
		}
	}
	if len(bad) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, bad)
		return none, false
	}
	return out, true
}

// parsePosition reads a report's cursor: "time|id|n", n the row's part of its document.
func parsePosition(v string) (at time.Time, id uuid.UUID, n int, ok bool) {
	parts := append(strings.Split(v, "|"), "", "")
	at, errAt := time.Parse(time.RFC3339Nano, parts[0])
	id, errID := uuid.Parse(parts[1])
	n, errN := strconv.Atoi(parts[2])
	return at, id, n, errAt == nil && errID == nil && errN == nil
}

func position(at time.Time, id string, n int) string {
	return at.UTC().Format(time.RFC3339Nano) + "|" + id + "|" + strconv.Itoa(n)
}

func yesNo(b bool) tablehttp.Cell {
	if b {
		return tablehttp.Text("Yes")
	}
	return tablehttp.Text("No")
}

func textCol[T any](key, label string, priority int, value func(T) string) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a report's row; it is only handed to value.
	return exportColumn(key, label, tablehttp.KindText, priority, func(v T) tablehttp.Cell { return tablehttp.Text(value(v)) })
}

func moneyCol[T any](key, label string, priority int, value func(T) int64) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a report's row; it is only handed to value.
	return exportColumn(key, label, tablehttp.KindMoney, priority, func(v T) tablehttp.Cell { return tablehttp.Money(value(v)) })
}

func purchaseRegisterColumns(int) []tablehttp.Column[query.PurchaseRegisterRow] {
	type row = query.PurchaseRegisterRow
	money := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		return summed(moneyCol(key, label, priority, value))
	}
	return []tablehttp.Column[row]{
		exportColumn("date", "Bill date", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.Date) }),
		textCol("document", "Document", 2, func(v row) string { return documentLabel(v.Kind) }),
		textCol("number", "Our number", 1, func(v row) string { return v.Number }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("gstin", "Supplier GSTIN", 3, func(v row) string { return v.GSTIN }),
		textCol("supplier_state", "Supplier state", 3, func(v row) string { return v.SupplierState }),
		textCol("invoice_number", "Supplier invoice", 2, func(v row) string { return v.InvoiceNo }),
		textCol("rate", "GST rate", 2, func(v row) string { return rateLabel(v.RateBps) }),
		money("taxable", "Taxable value", 2, func(v row) int64 { return v.TaxablePaise }),
		money("cgst", "CGST", 3, func(v row) int64 { return v.CGSTPaise }),
		money("sgst", "SGST", 3, func(v row) int64 { return v.SGSTPaise }),
		money("igst", "IGST", 3, func(v row) int64 { return v.IGSTPaise }),
		money("tax", "Tax", 1, func(v row) int64 { return v.TaxPaise }),
		exportColumn("itc_eligible", "ITC eligible", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return yesNo(v.ITCEligible) }),
		money("itc", "ITC", 1, func(v row) int64 { return v.ITCPaise }),
		exportColumn("held", "Held", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return yesNo(v.Held) }),
		money("tcs", "TCS", 3, func(v row) int64 { return v.TCSPaise }),
	}
}

func itcSummaryColumns() []tablehttp.Column[query.CreditSummaryRow] {
	type row = query.CreditSummaryRow
	money := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		return summed(moneyCol(key, label, priority, value))
	}
	return []tablehttp.Column[row]{
		textCol("month", "Month", 1, func(v row) string { return v.Month }),
		money("taxable", "Bills taxable value", 2, func(v row) int64 { return v.TaxablePaise }),
		money("eligible_cgst", "ITC eligible CGST", 2, func(v row) int64 { return v.EligibleCGST }),
		money("eligible_sgst", "ITC eligible SGST", 2, func(v row) int64 { return v.EligibleSGST }),
		money("eligible_igst", "ITC eligible IGST", 2, func(v row) int64 { return v.EligibleIGST }),
		money("reversed_cgst", "ITC reversed CGST", 3, func(v row) int64 { return v.ReversedCGST }),
		money("reversed_sgst", "ITC reversed SGST", 3, func(v row) int64 { return v.ReversedSGST }),
		money("reversed_igst", "ITC reversed IGST", 3, func(v row) int64 { return v.ReversedIGST }),
		money("net_itc", "Net ITC", 1, func(v row) int64 { return v.NetITCPaise }),
		money("held_itc", "ITC held for review", 2, func(v row) int64 { return v.HeldITCPaise }),
	}
}

// reportMeta is a purchase report's envelope.
func (s server) reportMeta(key, title string, period reportperiod.Period) tablehttp.ReportMeta {
	return tablehttp.ReportMeta{Key: key, Title: title, Period: period, GeneratedAt: s.exporter.Now().UTC()}
}

func purchaseRegisterExport(s server) tablehttp.ListExport[query.PurchaseRegisterRow, query.PurchaseRegisterQuery] {
	p := permission.IdentityPermissions.Reports.Purchase
	return tablehttp.ListExport[query.PurchaseRegisterRow, query.PurchaseRegisterQuery]{
		Route: purchaseRegisterExportRoute, Name: "Purchase register", Stem: "purchase-register", Permissions: []string{p.Export, p.View},
		Spec: purchaseRegisterSpec, Totals: true, Columns: purchaseRegisterColumns,
		Note: noteExport, Request: s.purchaseRegisterRequest,
		Count: func(ctx context.Context, q query.PurchaseRegisterQuery, limit int) (int, error) {
			return s.a.Queries.PurchaseRegister.Count(ctx, q, limit)
		},
		Offset: func(context.Context) (int, error) { return company.BusinessDayOffsetMinutes(), nil },
		Page: func(ctx context.Context, q query.PurchaseRegisterQuery) ([]query.PurchaseRegisterRow, string, error) {
			q.Limit = tablehttp.ExportPageSize
			page, err := s.a.Queries.PurchaseRegister.Handle(ctx, q)
			next := ""
			if page.HasMore {
				last := page.Items[len(page.Items)-1]
				next = position(last.At, last.ID, last.RateBps)
			}
			return page.Items, next, err
		},
	}
}

// purchaseLinesRequest parses the purchase lines' filters; the export replays it.
func (s server) purchaseLinesRequest(w http.ResponseWriter, r *http.Request) (query.PurchaseLinesQuery, bool) {
	var none query.PurchaseLinesQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	q := r.URL.Query()
	period, refusal := tablehttp.ParsePeriod(q)
	if refusal != nil {
		refusal.Write(w)
		return none, false
	}
	out := query.PurchaseLinesQuery{TenantID: tid, Period: period}
	bad := map[string][]string{}
	refuse := func(key string) { bad[key] = []string{"not_allowed"} }
	if v := q.Get("supplier_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			refuse("supplier_id")
		}
		out.SupplierID = id.String()
	}
	switch out.ItemKind = q.Get("item_kind"); out.ItemKind {
	case "", string(goodsreceipt.LineProduct), string(goodsreceipt.LineMaterial):
	default:
		refuse("item_kind")
	}
	if v := q.Get("cursor"); v != "" {
		var ok bool
		if out.After.At, out.After.ID, out.After.Line, ok = parsePosition(v); !ok {
			refuse("cursor")
		}
	}
	if len(bad) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, bad)
		return none, false
	}
	return out, true
}

func purchaseLinesColumns(int) []tablehttp.Column[query.PurchaseLineRow] {
	type row = query.PurchaseLineRow
	date := func(key, label string, priority int, value func(row) time.Time) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindDate, priority, func(v row) tablehttp.Cell { return tablehttp.Date(value(v)) })
	}
	quantity := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		return summed(exportColumn(key, label, tablehttp.KindQuantity, priority, func(v row) tablehttp.Cell { return tablehttp.Quantity(value(v)) }))
	}
	return []tablehttp.Column[row]{
		date("date", "Bill date", 1, func(v row) time.Time { return v.Date }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("drug_licence", "Supplier drug licence", 3, func(v row) string { return v.DrugLicence }),
		textCol("invoice_number", "Supplier invoice", 2, func(v row) string { return v.InvoiceNo }),
		textCol("item", "Item", 1, func(v row) string { return v.Item }),
		textCol("hsn", "HSN", 3, func(v row) string { return v.HSN }),
		textCol("batch", "Batch", 1, func(v row) string { return v.Batch }),
		date("mfg", "Mfg", 3, func(v row) time.Time { return v.Mfg }),
		date("expiry", "Expiry", 2, func(v row) time.Time { return v.Expiry }),
		quantity("qty", "Qty", 1, func(v row) int64 { return v.Qty }),
		quantity("free_qty", "Free qty", 2, func(v row) int64 { return v.FreeQty }),
		moneyCol("rate", "Rate", 2, func(v row) int64 { return v.RatePaise }),
		summed(moneyCol("taxable", "Taxable value", 2, func(v row) int64 { return v.TaxablePaise })),
		summed(moneyCol("tax", "Tax", 3, func(v row) int64 { return v.TaxPaise })),
	}
}

func purchaseLinesExport(s server) tablehttp.ListExport[query.PurchaseLineRow, query.PurchaseLinesQuery] {
	p := permission.IdentityPermissions.Reports.Purchase
	return tablehttp.ListExport[query.PurchaseLineRow, query.PurchaseLinesQuery]{
		Route: purchaseLinesExportRoute, Name: "Purchase lines", Stem: "purchase-lines", Permissions: []string{p.Export, p.View},
		Spec: purchaseLinesSpec, Totals: true, Columns: purchaseLinesColumns,
		Note: noteExport, Request: s.purchaseLinesRequest,
		Count: func(ctx context.Context, q query.PurchaseLinesQuery, limit int) (int, error) {
			return s.a.Queries.PurchaseLines.Count(ctx, q, limit)
		},
		Offset: func(context.Context) (int, error) { return company.BusinessDayOffsetMinutes(), nil },
		Page: func(ctx context.Context, q query.PurchaseLinesQuery) ([]query.PurchaseLineRow, string, error) {
			q.Limit = tablehttp.ExportPageSize
			page, err := s.a.Queries.PurchaseLines.Handle(ctx, q)
			next := ""
			if page.HasMore {
				last := page.Items[len(page.Items)-1]
				next = position(last.At, last.BillID, last.Line)
			}
			return page.Items, next, err
		},
	}
}

// purchaseRegisterReport is the purchase register on the report contract v1.
func purchaseRegisterReport(s server) tablehttp.Report[query.PurchaseRegisterRow, query.PurchaseRegisterQuery] {
	type row = query.PurchaseRegisterRow
	return tablehttp.Report[row, query.PurchaseRegisterQuery]{
		ListExport: purchaseRegisterExport(s),
		Rows: func(ctx context.Context, q query.PurchaseRegisterQuery) ([]row, error) {
			// one row past the cap, so a period that does not fit is refused
			q.After, q.Limit = query.PurchaseRegisterAfter{}, reportperiod.MaxReportRows+1
			page, err := s.a.Queries.PurchaseRegister.Handle(ctx, q)
			return page.Items, err
		},
		Ref: func(v row) *tablehttp.Ref {
			if v.Kind == query.RegisterBillCancellation {
				return &tablehttp.Ref{Kind: query.RegisterBill, ID: v.ID}
			}
			return &tablehttp.Ref{Kind: v.Kind, ID: v.ID}
		},
		Fail: func(w http.ResponseWriter, r *http.Request, err error) { s.fail(w, r, err, "purchase register") },
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "supplier", Label: "Supplier", IDName: "supplier_id", Value: func(v row) (string, string) { return v.SupplierID, v.SupplierName }},
			{Key: "document", Label: "Document", Value: func(v row) (string, string) { return v.Kind, documentLabel(v.Kind) }},
			{Key: "rate", Label: "GST rate", Value: func(v row) (string, string) { return strconv.Itoa(v.RateBps), rateLabel(v.RateBps) }},
		},
	}
}

// purchaseLinesReport is the purchase lines on the report contract v1.
func purchaseLinesReport(s server) tablehttp.Report[query.PurchaseLineRow, query.PurchaseLinesQuery] {
	type row = query.PurchaseLineRow
	return tablehttp.Report[row, query.PurchaseLinesQuery]{
		ListExport: purchaseLinesExport(s),
		Rows: func(ctx context.Context, q query.PurchaseLinesQuery) ([]row, error) {
			q.After, q.Limit = query.PurchaseLinesAfter{}, reportperiod.MaxReportRows+1
			page, err := s.a.Queries.PurchaseLines.Handle(ctx, q)
			return page.Items, err
		},
		Ref:  func(v row) *tablehttp.Ref { return &tablehttp.Ref{Kind: query.RegisterBill, ID: v.BillID} },
		Fail: func(w http.ResponseWriter, r *http.Request, err error) { s.fail(w, r, err, "purchase lines") },
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "item", Label: "Item", Value: func(v row) (string, string) { return v.Item, v.Item }},
			{Key: "hsn", Label: "HSN", Value: func(v row) (string, string) { return v.HSN, v.HSN }},
		},
	}
}

// msmeRequest parses the MSME report's filters; the export replays it.
func msmeRequest(w http.ResponseWriter, r *http.Request) (query.MSMEOutstandingQuery, bool) {
	var none query.MSMEOutstandingQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	q := r.URL.Query()
	period, refusal := tablehttp.ParsePeriod(q)
	if refusal != nil {
		refusal.Write(w)
		return none, false
	}
	out := query.MSMEOutstandingQuery{TenantID: tid, Period: period}
	bad := map[string][]string{}
	refuse := func(key string) { bad[key] = []string{"not_allowed"} }
	if v := q.Get("supplier_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			refuse("supplier_id")
		}
		out.SupplierID = id.String()
	}
	switch out.Category = q.Get("category"); out.Category {
	case "", "micro", "small":
	default:
		refuse("category")
	}
	switch q.Get("overdue_only") {
	case "", "false":
	case "true":
		out.OverdueOnly = true
	default:
		refuse("overdue_only")
	}
	if len(bad) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, bad)
		return none, false
	}
	return out, true
}

func msmeColumns(int) []tablehttp.Column[query.MSMEOutstandingRow] {
	type row = query.MSMEOutstandingRow
	date := func(key, label string, priority int, value func(row) time.Time) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindDate, priority, func(v row) tablehttp.Cell { return tablehttp.Date(value(v)) })
	}
	return []tablehttp.Column[row]{
		date("msme_due", "MSME due date", 1, func(v row) time.Time { return v.MSMEDue }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("category", "MSME category", 2, func(v row) string { return v.Category }),
		textCol("udyam", "Udyam number", 3, func(v row) string { return v.Udyam }),
		textCol("bill_number", "Bill", 1, func(v row) string { return v.Number }),
		date("bill_date", "Bill date", 2, func(v row) time.Time { return v.BillDate }),
		date("agreed_due", "Agreed due date", 3, func(v row) time.Time { return v.AgreedDue }),
		exportColumn("days_past_msme_due", "Days past MSME date", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.DaysPastDue)) }),
		summed(moneyCol("outstanding", "Outstanding", 1, func(v row) int64 { return v.OutstandingPaise })),
		summed(moneyCol("at_risk_43bh", "At risk under 43B(h)", 2, func(v row) int64 { return v.AtRiskPaise })),
	}
}

// msmeReport is what is unpaid to micro and small suppliers.
func msmeReport(s server) tablehttp.Report[query.MSMEOutstandingRow, query.MSMEOutstandingQuery] {
	type row = query.MSMEOutstandingRow
	p := permission.IdentityPermissions.Reports.Purchase
	return tablehttp.Report[row, query.MSMEOutstandingQuery]{
		ListExport: tablehttp.ListExport[row, query.MSMEOutstandingQuery]{
			Route: msmeExportRoute, Name: "MSME outstanding", Stem: "msme-outstandings", Permissions: []string{p.Export, p.View},
			Spec: msmeSpec, Columns: msmeColumns, Note: noteExport, Request: msmeRequest,
			Offset: func(context.Context) (int, error) { return company.BusinessDayOffsetMinutes(), nil },
		},
		Ref: func(v row) *tablehttp.Ref {
			if v.Kind == query.RegisterBill {
				return &tablehttp.Ref{Kind: v.Kind, ID: v.ID}
			}
			return &tablehttp.Ref{Kind: "supplier", ID: v.SupplierID}
		},
		Fail: func(w http.ResponseWriter, r *http.Request, err error) { s.fail(w, r, err, "msme outstanding") },
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "supplier", Label: "Supplier", IDName: "supplier_id", Value: func(v row) (string, string) { return v.SupplierID, v.SupplierName }},
			{Key: "category", Label: "MSME category", Value: func(v row) (string, string) { return v.Category, v.Category }},
		},
	}.Whole(func(ctx context.Context, q query.MSMEOutstandingQuery, limit int) ([]row, error) {
		q.Now, q.Limit = s.exporter.Now(), limit
		return s.a.Queries.MSMEOutstanding.Handle(ctx, q)
	})
}

func documentLabel(kind string) string {
	switch kind {
	case query.RegisterDebitNote:
		return "Debit note"
	case query.RegisterBillCancellation:
		return "Bill cancellation"
	}
	return "Bill"
}

func rateLabel(bps int) string { return fmt.Sprintf("%g%%", float64(bps)/100) }

func (s server) itcSummary(w http.ResponseWriter, r *http.Request) {
	q, ok := itcSummaryRequest(w, r)
	if !ok {
		return
	}
	rows, err := s.a.Queries.ITCSummary.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "itc summary")
		return
	}
	tablehttp.WriteReport(w, s.reportMeta("itc-summary", itcSummaryExportName, q.Period), itcSummaryColumns(), rows, nil)
}

func itcSummaryRequest(w http.ResponseWriter, r *http.Request) (query.CreditSummaryQuery, bool) {
	var none query.CreditSummaryQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	period, refusal := tablehttp.ParsePeriod(r.URL.Query())
	if refusal != nil {
		refusal.Write(w)
		return none, false
	}
	return query.CreditSummaryQuery{TenantID: tid, Period: period}, true
}

// itcSummaryExport records an ask for the summary's file; the export job builds it (ADR 0094).
func (s server) itcSummaryExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	params := tablehttp.AuditFilters(q, []string{"from", "to"}, nil)
	note := func(ctx context.Context, o tablehttp.Outcome) {
		authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: params})
	}
	if _, ok := itcSummaryRequest(w, r); !ok {
		format, _ := tablehttp.ParseFormat(q.Get("format"), itcSummaryFormats...)
		note(r.Context(), tablehttp.Outcome{Format: format, Refused: true})
		return
	}
	s.exporter.Accept(w, r, s.requests, tablehttp.AcceptSpec{
		Route: itcSummaryExportRoute, Name: itcSummaryExportName, Formats: itcSummaryFormats, Note: note,
		// a row a month: never over a file's cap
		Probe: func(context.Context, int) (int, error) { return 0, nil },
	})
}

func (s server) buildITCSummaryFile(ctx context.Context, format tablehttp.Format, q url.Values, w io.Writer) (tablehttp.Built, error) {
	var none tablehttp.Built
	tid, _, ok := authn.ExportCaller(ctx)
	period, refusal := tablehttp.ParsePeriod(q)
	if !ok || refusal != nil {
		return none, errors.New("itc summary: the ask has no caller or period")
	}
	months, err := s.a.Queries.ITCSummary.Handle(ctx, query.CreditSummaryQuery{TenantID: tid, Period: period})
	if err != nil {
		return none, fmt.Errorf("itc summary: %w", err)
	}
	rows, err := tablehttp.WriteList(ctx, w, format,
		tablehttp.Export[query.CreditSummaryRow]{Sheet: itcSummaryExportName, Columns: itcSummaryColumns(), Totals: true},
		func(_ context.Context, yield func(query.CreditSummaryRow) bool) error {
			slices.Values(months)(yield)
			return nil
		})
	if err != nil {
		return none, fmt.Errorf("itc summary: write: %w", err)
	}
	name := "itc-summary-" + period.From.Format(time.DateOnly) + "-to-" + period.To.Format(time.DateOnly)
	return tablehttp.Built{FileName: name + "." + string(format), ContentType: tablehttp.ContentType(format), Rows: rows}, nil
}

// reportBuilders are the builders of the purchase reports' files.
func reportBuilders(s server) []tablehttp.Builder {
	p := permission.IdentityPermissions.Reports.GST
	return []tablehttp.Builder{
		purchaseRegisterReport(s).Builder(s.exporter),
		purchaseLinesReport(s).Builder(s.exporter),
		msmeReport(s).Builder(s.exporter),
		{Name: itcSummaryExportName, Route: itcSummaryExportRoute, Permissions: []string{p.Export, p.View}, Build: s.buildITCSummaryFile},
	}
}

// reportRoutes registers the report screens and their files. A report is company wide.
func (s server) reportRoutes(mux *http.ServeMux, verifier authn.Verifier, stampValidator authn.StampValidator) {
	purchase, gst := permission.IdentityPermissions.Reports.Purchase, permission.IdentityPermissions.Reports.GST
	view := authn.RequirePermission(verifier, stampValidator, purchase.View)
	export := authn.RequirePermission(verifier, stampValidator, purchase.Export)
	gstView := authn.RequirePermission(verifier, stampValidator, gst.View)
	gstExport := authn.RequirePermission(verifier, stampValidator, gst.Export)

	mux.Handle("GET /api/v1/purchase/reports/purchase-registers", authn.RejectTenantScope(view(purchaseRegisterReport(s).Screen(s.exporter))))
	mux.Handle("POST /api/v1/purchase/reports/purchase-registers/export",
		authn.RejectTenantScope(view(export(purchaseRegisterReport(s).ExportHandler(s.exporter, s.requests)))))
	mux.Handle("GET /api/v1/purchase/reports/purchase-lines", authn.RejectTenantScope(view(purchaseLinesReport(s).Screen(s.exporter))))
	mux.Handle("POST /api/v1/purchase/reports/purchase-lines/export",
		authn.RejectTenantScope(view(export(purchaseLinesReport(s).ExportHandler(s.exporter, s.requests)))))
	mux.Handle("GET /api/v1/purchase/reports/msme-outstandings", authn.RejectTenantScope(view(msmeReport(s).Screen(s.exporter))))
	mux.Handle("POST /api/v1/purchase/reports/msme-outstandings/export",
		authn.RejectTenantScope(view(export(msmeReport(s).ExportHandler(s.exporter, s.requests)))))
	mux.Handle("GET /api/v1/purchase/reports/itc-summaries", authn.RejectTenantScope(gstView(http.HandlerFunc(s.itcSummary))))
	mux.Handle("POST /api/v1/purchase/reports/itc-summaries/export",
		authn.RejectTenantScope(gstView(gstExport(http.HandlerFunc(s.itcSummaryExport)))))
}
