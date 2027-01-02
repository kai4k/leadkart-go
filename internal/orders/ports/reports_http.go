// reports_http.go — the orders reports on the report contract (ADR 0092) and their files.

package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

const salesRegisterExportRoute = "POST /api/v1/orders/reports/sales-registers/export"

// salesRegisterRequest is one page of the register as a request asks for it.
type salesRegisterRequest struct {
	query.SalesRegisterQuery
}

// salesRegisterListRequest parses the register's filters and the caller's scope; the export replays it.
func salesRegisterListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (salesRegisterRequest, bool) {
	var none salesRegisterRequest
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
	out := salesRegisterRequest{SalesRegisterQuery: query.SalesRegisterQuery{TenantID: tid}}
	bad := map[string][]string{}
	id := func(key string) string {
		v := q.Get(key)
		if v == "" {
			return ""
		}
		parsed, err := uuid.Parse(v)
		if err != nil {
			bad[key] = []string{"not_allowed"}
		}
		return parsed.String()
	}
	out.CustomerID, out.SellerID = id("customer_id"), id("seller_id")
	switch out.Kind = q.Get("kind"); out.Kind {
	case "", query.RegisterInvoice, query.RegisterCreditNote:
	default:
		bad["kind"] = []string{"not_allowed"}
	}
	if out.PlaceOfSupply = q.Get("place_of_supply"); out.PlaceOfSupply != "" && !gststate.IsKnownCode(out.PlaceOfSupply) {
		bad["place_of_supply"] = []string{"not_allowed"}
	}
	if v := q.Get("registered"); v != "" {
		registered, err := strconv.ParseBool(v)
		if err != nil {
			bad["registered"] = []string{"not_allowed"}
		}
		out.Registered = &registered
	}
	if v := q.Get("cursor"); v != "" {
		at, rowID, _ := strings.Cut(v, "|")
		var errAt, errID error
		out.After.At, errAt = time.Parse(time.RFC3339Nano, at)
		out.After.ID, errID = uuid.Parse(rowID)
		if errAt != nil || errID != nil {
			bad["cursor"] = []string{"not_allowed"}
		}
	}
	if len(bad) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, bad)
		return none, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "sales register: resolve scope", err)
		return none, false
	}
	out.Scope = scope
	out.Period, err = query.PeriodOf(r.Context(), tid, period, a.Queries.GetPolicy)
	if err != nil {
		internal(w, log, r, "sales register: period", err)
		return none, false
	}
	return out, true
}

var registerKindLabels = map[string]string{
	query.RegisterInvoice: "Invoice", query.RegisterCreditNote: "Credit note", query.RegisterCancellationNote: "Cancellation note",
}

func salesRegisterColumns(int) []tablehttp.Column[query.SalesRegisterRow] {
	type row = query.SalesRegisterRow
	money := func(key, label string, priority int, paise func(row) int64) tablehttp.Column[row] {
		c := exportColumn(key, label, tablehttp.KindMoney, priority, func(v row) tablehttp.Cell { return tablehttp.Money(paise(v)) })
		c.Total = true
		return c
	}
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindText, priority, func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) })
	}
	return []tablehttp.Column[row]{
		exportColumn("date", "Date", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.Day) }),
		text("document", "Document", 2, func(v row) string { return registerKindLabels[v.Kind] }),
		text("number", "Number", 1, func(v row) string { return v.Number }),
		text("customer", "Customer", 1, func(v row) string { return v.CustomerName }),
		text("gstin", "Customer GSTIN", 3, func(v row) string { return v.GSTIN }),
		text("place_of_supply", "Place of supply", 3, func(v row) string { return v.PlaceOfSupply }),
		text("seller", "Seller", 2, func(v row) string { return v.SellerName }),
		money("taxable", "Taxable value", 2, func(v row) int64 { return v.TaxablePaise }),
		money("cgst", "CGST", 3, func(v row) int64 { return v.CGSTPaise }),
		money("sgst", "SGST", 3, func(v row) int64 { return v.SGSTPaise }),
		money("igst", "IGST", 3, func(v row) int64 { return v.IGSTPaise }),
		money("round_off", "Round off", 3, func(v row) int64 { return v.RoundOffPaise }),
		money("total", "Total", 1, func(v row) int64 { return v.TotalPaise }),
	}
}

func salesRegisterExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.SalesRegisterRow, salesRegisterRequest] {
	p := permission.IdentityPermissions.Reports.Sales
	return listExport(a, tablehttp.ListExport[query.SalesRegisterRow, salesRegisterRequest]{
		Route: salesRegisterExportRoute, Name: "Sales register", Stem: "sales-register", Permissions: []string{p.Export, p.View},
		Spec: salesRegisterSpec, Totals: true, Columns: salesRegisterColumns,
		Request: func(w http.ResponseWriter, r *http.Request) (salesRegisterRequest, bool) {
			return salesRegisterListRequest(w, r, log, a)
		},
		Count: func(ctx context.Context, q salesRegisterRequest, limit int) (int, error) {
			return a.Queries.SalesRegister.Count(ctx, q.SalesRegisterQuery, limit)
		},
		Page: func(ctx context.Context, q salesRegisterRequest) ([]query.SalesRegisterRow, string, error) {
			q.Limit = tablehttp.ExportPageSize
			page, err := a.Queries.SalesRegister.Handle(ctx, q.SalesRegisterQuery)
			next := ""
			if page.HasMore {
				last := page.Items[len(page.Items)-1]
				next = last.IssuedAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID
			}
			return page.Items, next, err
		},
	})
}

// salesRegisterReport is the sales register on the report contract v1.
func salesRegisterReport(log *slog.Logger, a app.Application) tablehttp.Report[query.SalesRegisterRow, salesRegisterRequest] {
	type row = query.SalesRegisterRow
	return tablehttp.Report[row, salesRegisterRequest]{
		ListExport: salesRegisterExport(log, a),
		Rows: func(ctx context.Context, q salesRegisterRequest) ([]row, error) {
			// one row past the cap, so a period that does not fit is refused
			q.After, q.Limit = query.RegisterAfter{}, reportperiod.MaxReportRows+1
			page, err := a.Queries.SalesRegister.Handle(ctx, q.SalesRegisterQuery)
			return page.Items, err
		},
		Ref: func(v row) *tablehttp.Ref {
			if v.OrderID == "" {
				return nil // a note against an opening bill has no order
			}
			return &tablehttp.Ref{Kind: "order", ID: v.OrderID}
		},
		Fail: func(w http.ResponseWriter, r *http.Request, err error) {
			var refusal *tablehttp.Refusal
			if errors.As(exportRefusal(err), &refusal) {
				refusal.Write(w)
				return
			}
			internal(w, log, r, "sales register", err)
		},
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: func(v row) (string, string) { return v.CustomerLeadID, v.CustomerName }},
			{Key: "seller", Label: "Seller", IDName: "membership_id", Value: func(v row) (string, string) { return v.SellerID, v.SellerName }},
			{Key: "place_of_supply", Label: "Place of supply", Value: func(v row) (string, string) { return v.PlaceOfSupply, v.PlaceOfSupply }},
			{Key: "document", Label: "Document", Value: func(v row) (string, string) { return v.Kind, registerKindLabels[v.Kind] }},
		},
	}
}

// addReportRoutes registers the report screens and their files.
func addReportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	sales := permission.IdentityPermissions.Reports.Sales
	salesView := authn.RequirePermission(verifier, stampValidator, sales.View)
	salesExport := authn.RequirePermission(verifier, stampValidator, sales.Export)

	mux.Handle("GET /api/v1/orders/reports/sales-registers", authn.RejectTenantScope(salesView(salesRegisterReport(log, a).Screen(exporter))))
	gstView := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Reports.GST.View)
	mux.Handle("GET /api/v1/orders/reports/gstr-1-returns", authn.RejectTenantScope(gstView(handleGstr1(log, a, exporter))))
	gstExport := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Reports.GST.Export)
	mux.Handle("POST /api/v1/orders/reports/gstr-1-returns/export",
		authn.RejectTenantScope(gstView(gstExport(handleGstr1Export(log, a, exporter, requests)))))
	mux.Handle("GET /api/v1/orders/reports/gstr-3b-returns", authn.RejectTenantScope(gstView(handleGstr3b(log, a, exporter))))
	mux.Handle("POST /api/v1/orders/reports/gstr-3b-returns/export",
		authn.RejectTenantScope(gstView(gstExport(handleGstr3bExport(log, a, exporter, requests)))))
	mux.Handle("POST /api/v1/orders/reports/sales-registers/export",
		authn.RejectTenantScope(salesView(salesExport(salesRegisterReport(log, a).ExportHandler(exporter, requests)))))
	addStandardReportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)
}
