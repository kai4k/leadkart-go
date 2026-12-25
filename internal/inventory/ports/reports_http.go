// reports_http.go — the stock reports (PBI-35): stock summary, stock on a day, stock near expiry.

package ports

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

const (
	reportsPath      = "/api/v1/inventory/reports/"
	monthLabelLayout = "Jan 2006"
)

// stockReportRequest reads a stock report's period and filters.
func stockReportRequest(w http.ResponseWriter, r *http.Request) (query.StockReportQuery, bool) {
	var none query.StockReportQuery
	tid, ok := callerCompany(w, r)
	if !ok {
		return none, false
	}
	q := r.URL.Query()
	period, refusal := tablehttp.ParsePeriod(q)
	if refusal != nil {
		refusal.Write(w)
		return none, false
	}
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
	day := func(key string) *time.Time {
		v := q.Get(key)
		if v == "" {
			return nil
		}
		parsed, err := time.Parse(time.DateOnly, v)
		if err != nil {
			bad[key] = []string{"not_allowed"}
		}
		return &parsed
	}
	out := query.StockReportQuery{TenantID: tid, Period: period, WithMovement: true, Filter: query.StockFilter{
		ProductID: id("product_id"), ScheduleID: id("schedule_id"), Manufacturer: strings.TrimSpace(q.Get("manufacturer")),
		ExpiryFrom: day("expiry_from"), ExpiryTo: day("expiry_to"),
	}}
	if v := q.Get("with_movement"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			bad["with_movement"] = []string{"not_allowed"}
		}
		out.WithMovement = b
	}
	if len(bad) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, listquery.CodeInvalidFilter, bad)
		return none, false
	}
	out.ByBatch = out.Filter.ProductID != "" || out.Filter.Manufacturer != "" || q.Get("group") != ""
	return out, true
}

type stockReportDef struct {
	path, name string
	columns    func(int) []tablehttp.Column[query.StockRow]
	load       func(context.Context, query.StockReportQuery, int) ([]query.StockRow, error)
	dimensions []tablehttp.Dimension[query.StockRow]
}

func stockReport(log *slog.Logger, a app.Application, spec *listquery.ListSpec, d stockReportDef) tablehttp.Report[query.StockRow, query.StockReportQuery] {
	p := permission.IdentityPermissions.Reports.Stock
	bills := permission.IdentityPermissions.Purchase.Bills.Read
	return tablehttp.Report[query.StockRow, query.StockReportQuery]{
		ListExport: tablehttp.ListExport[query.StockRow, query.StockReportQuery]{
			Route: "POST " + reportsPath + d.path + "/export", Name: d.name, Stem: d.path,
			Permissions: []string{p.Export, p.View, permission.IdentityPermissions.Inventory.Stock.Read},
			IfHeld:      []string{bills}, Spec: spec, Columns: d.columns, TextParams: []string{"manufacturer"},
			Note: noteExport, Request: stockReportRequest,
			Offset: companyOffset(a.Queries.ListBatchRegister.CompanyOffsetMinutes),
		},
		Ref: func(row query.StockRow) *tablehttp.Ref {
			if row.BatchID != "" {
				return &tablehttp.Ref{Kind: "batch", ID: row.BatchID}
			}
			return &tablehttp.Ref{Kind: "product", ID: row.ProductID}
		},
		Fail: func(w http.ResponseWriter, r *http.Request, err error) {
			log.ErrorContext(r.Context(), d.name+" report", slog.Any("error", err))
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		},
		Dimensions: d.dimensions,
	}.Whole(func(ctx context.Context, q query.StockReportQuery, limit int) ([]query.StockRow, error) {
		q.SeesCost = authn.Satisfies(ctx, bills)
		return d.load(ctx, q, limit)
	})
}

var (
	byManufacturer = tablehttp.Dimension[query.StockRow]{Key: "manufacturer", Label: "Manufacturer", Value: func(r query.StockRow) (string, string) {
		return r.Manufacturer, r.Manufacturer
	}}
	byProduct = tablehttp.Dimension[query.StockRow]{Key: "product", Label: "Product", IDName: "product_id", Value: func(r query.StockRow) (string, string) {
		return r.ProductID, r.Product
	}}
	byExpiryMonth = tablehttp.Dimension[query.StockRow]{Key: "expiry_month", Label: "Expiry month", Value: func(r query.StockRow) (string, string) {
		if r.Expiry == nil {
			return "", ""
		}
		return r.Expiry.Format(expiry.MonthLayout), r.Expiry.Format(monthLabelLayout)
	}}
)

func stockReports(log *slog.Logger, a app.Application) []tablehttp.Report[query.StockRow, query.StockReportQuery] {
	h := a.Queries.StockReports
	return []tablehttp.Report[query.StockRow, query.StockReportQuery]{
		stockReport(log, a, stockSummarySpec, stockReportDef{
			path: "stock-summaries", name: "Stock summary", columns: stockSummaryColumns,
			load: h.Summary, dimensions: []tablehttp.Dimension[query.StockRow]{byManufacturer, byProduct},
		}),
		stockReport(log, a, stockPositionSpec, stockReportDef{
			path: "stock-positions", name: "Stock on a day", columns: stockPositionColumns,
			load: h.AsOf, dimensions: []tablehttp.Dimension[query.StockRow]{byManufacturer, byProduct},
		}),
		stockReport(log, a, nearExpirySpec, stockReportDef{
			path: "near-expiries", name: "Near expiry stock", columns: nearExpiryColumns,
			load: h.NearExpiry, dimensions: []tablehttp.Dimension[query.StockRow]{byExpiryMonth, byManufacturer},
		}),
	}
}

func stockText(key, label string, priority int, value func(query.StockRow) string) tablehttp.Column[query.StockRow] {
	return exportColumn(key, label, tablehttp.KindText, priority, func(r query.StockRow) tablehttp.Cell { return tablehttp.Text(value(r)) })
}

func stockQuantity(key, label string, priority int, value func(query.StockRow) int64) tablehttp.Column[query.StockRow] {
	c := exportColumn(key, label, tablehttp.KindQuantity, priority, func(r query.StockRow) tablehttp.Cell { return tablehttp.Quantity(value(r)) })
	c.Total = true
	return c
}

func stockValue(key, label string, priority int, value func(query.StockRow) query.StockValue) tablehttp.Column[query.StockRow] {
	c := exportColumn(key, label, tablehttp.KindMoney, priority, func(r query.StockRow) tablehttp.Cell {
		if v := value(r); v.Shown() {
			return tablehttp.Money(v.Paise)
		}
		return tablehttp.Empty(tablehttp.KindMoney)
	})
	c.Total = true
	return c
}

// stockNames are the columns that say which stock a row is.
func stockNames() []tablehttp.Column[query.StockRow] {
	return []tablehttp.Column[query.StockRow]{
		stockText("product", "Product", 1, func(r query.StockRow) string { return r.Product }),
		stockText("batch_number", "Batch", 2, func(r query.StockRow) string { return r.BatchNumber }),
		exportColumn("expiry", "Expiry", tablehttp.KindDate, 2, func(r query.StockRow) tablehttp.Cell {
			if r.Expiry == nil {
				return tablehttp.Empty(tablehttp.KindDate)
			}
			return tablehttp.Date(*r.Expiry)
		}),
	}
}

func valueKnown(known func(query.StockRow) bool) tablehttp.Column[query.StockRow] {
	return exportColumn("value_known", "All priced", tablehttp.KindFlag, 3, func(r query.StockRow) tablehttp.Cell { return tablehttp.Flag(known(r)) })
}

func stockSummaryColumns(int) []tablehttp.Column[query.StockRow] {
	return append(stockNames(),
		stockQuantity("opening", "Opening", 2, func(r query.StockRow) int64 { return r.Opening }),
		stockQuantity("in", "In", 2, func(r query.StockRow) int64 { return r.In }),
		stockQuantity("out", "Out", 2, func(r query.StockRow) int64 { return r.Out }),
		stockQuantity("adjusted", "Adjusted", 3, func(r query.StockRow) int64 { return r.Adjusted }),
		stockQuantity("closing", "Closing", 1, func(r query.StockRow) int64 { return r.Closing }),
		stockValue("opening_value", "Opening value at current batch cost", 3, func(r query.StockRow) query.StockValue { return r.OpeningCost }),
		stockValue("closing_value", "Closing value at current batch cost", 2, func(r query.StockRow) query.StockValue { return r.ClosingCost }),
		valueKnown(func(r query.StockRow) bool { return r.OpeningCost.Known() && r.ClosingCost.Known() }),
	)
}

func stockValuedColumns() []tablehttp.Column[query.StockRow] {
	return []tablehttp.Column[query.StockRow]{
		stockValue("value_cost", "Value at cost", 2, func(r query.StockRow) query.StockValue { return r.ClosingCost }),
		stockValue("value_mrp", "Value at MRP", 2, func(r query.StockRow) query.StockValue { return r.MRP }),
		valueKnown(func(r query.StockRow) bool { return r.ClosingCost.Known() && r.MRP.Known() }),
	}
}

func stockPositionColumns(int) []tablehttp.Column[query.StockRow] {
	cols := append(stockNames(), stockQuantity("closing", "Quantity", 1, func(r query.StockRow) int64 { return r.Closing }))
	return append(cols, stockValuedColumns()...)
}

func nearExpiryColumns(int) []tablehttp.Column[query.StockRow] {
	n := stockNames() // expiry first: the rows come soonest first, and the first column is the default sort
	cols := append([]tablehttp.Column[query.StockRow]{n[2], n[0], n[1]},
		exportColumn("days_left", "Days left", tablehttp.KindQuantity, 1, func(r query.StockRow) tablehttp.Cell { return tablehttp.Quantity(int64(r.DaysLeft)) }),
		stockQuantity("quantity", "Quantity", 1, func(r query.StockRow) int64 { return r.Closing }),
		stockQuantity("quarantined", "Quarantined", 3, func(r query.StockRow) int64 { return r.Quarantined }),
	)
	return append(cols, stockValuedColumns()...)
}

// addReportRoutes registers the stock reports: the report permission and the stock read.
func addReportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Reports.Stock
	view := authn.RequirePermission(verifier, stampValidator, p.View)
	export := authn.RequirePermission(verifier, stampValidator, p.Export)
	stock := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Inventory.Stock.Read)
	reports := stockReports(log, a)
	summaries, positions, nearing := reports[0], reports[1], reports[2]
	mux.Handle("GET /api/v1/inventory/reports/stock-summaries", authn.RejectTenantScope(view(stock(summaries.Screen(exporter)))))
	mux.Handle("POST /api/v1/inventory/reports/stock-summaries/export", authn.RejectTenantScope(view(stock(export(summaries.ExportHandler(exporter, requests))))))
	mux.Handle("GET /api/v1/inventory/reports/stock-positions", authn.RejectTenantScope(view(stock(positions.Screen(exporter)))))
	mux.Handle("POST /api/v1/inventory/reports/stock-positions/export", authn.RejectTenantScope(view(stock(export(positions.ExportHandler(exporter, requests))))))
	mux.Handle("GET /api/v1/inventory/reports/near-expiries", authn.RejectTenantScope(view(stock(nearing.Screen(exporter)))))
	mux.Handle("POST /api/v1/inventory/reports/near-expiries/export", authn.RejectTenantScope(view(stock(export(nearing.ExportHandler(exporter, requests))))))
}
