package ports

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

const (
	reportsPath    = "/api/v1/orders/reports/"
	orderRefKind   = "order"
	everyReportRow = math.MaxInt32
)

// standardRequest is the filters and scope every PBI-34 report takes.
type standardRequest struct{ query.StandardReportQuery }

func standardReportRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (standardRequest, bool) {
	var none standardRequest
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
	out := standardRequest{StandardReportQuery: query.StandardReportQuery{TenantID: tid}}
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
	if len(bad) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, bad)
		return none, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "report: resolve scope", err)
		return none, false
	}
	out.Scope = scope
	out.Period, err = query.PeriodOf(r.Context(), tid, period, a.Queries.GetPolicy)
	if err != nil {
		internal(w, log, r, "report: period", err)
		return none, false
	}
	return out, true
}

// standardDef is what differs between the reports; Load reads at most limit rows.
type standardDef[T any] struct { // arch-test:bare-any-generic — a report's row type.
	Path, Name, Read string
	Columns          func(int) []tablehttp.Column[T]
	Load             func(ctx context.Context, q query.StandardReportQuery, limit int) ([]T, error)
	Ref              func(T) *tablehttp.Ref
	Dimensions       []tablehttp.Dimension[T]
}

func standardReport[T any](log *slog.Logger, a app.Application, spec *listquery.ListSpec, d standardDef[T]) tablehttp.Report[T, standardRequest] { // arch-test:bare-any-generic — a report's row type.
	p := permission.IdentityPermissions.Reports.Sales
	return tablehttp.Report[T, standardRequest]{
		ListExport: listExport(a, tablehttp.ListExport[T, standardRequest]{
			Route: "POST " + reportsPath + d.Path + "/export", Name: d.Name, Stem: d.Path,
			Permissions: []string{p.Export, p.View, d.Read}, Spec: spec, Totals: true, Columns: d.Columns,
			Request: func(w http.ResponseWriter, r *http.Request) (standardRequest, bool) {
				return standardReportRequest(w, r, log, a)
			},
			Count: func(ctx context.Context, q standardRequest, limit int) (int, error) {
				rows, err := d.Load(ctx, q.StandardReportQuery, limit)
				return min(len(rows), limit), err
			},
			// shortcut: the file is read as one page, add a keyset when a report outgrows memory
			Page: func(ctx context.Context, q standardRequest) ([]T, string, error) {
				rows, err := d.Load(ctx, q.StandardReportQuery, everyReportRow)
				return rows, "", err
			},
		}),
		Rows: func(ctx context.Context, q standardRequest) ([]T, error) {
			// one row past the cap, so a period that does not fit is refused
			return d.Load(ctx, q.StandardReportQuery, reportperiod.MaxReportRows+1)
		},
		Ref: d.Ref,
		Fail: func(w http.ResponseWriter, r *http.Request, err error) {
			var refusal *tablehttp.Refusal
			if errors.As(exportRefusal(err), &refusal) {
				refusal.Write(w)
				return
			}
			internal(w, log, r, d.Name, err)
		},
		Dimensions: d.Dimensions,
	}
}

func orderRef(orderID string) *tablehttp.Ref {
	if orderID == "" {
		return nil
	}
	return &tablehttp.Ref{Kind: orderRefKind, ID: orderID}
}

func reportText[T any](key, label string, priority int, value func(T) string) tablehttp.Column[T] { // arch-test:bare-any-generic — a report's row type.
	return exportColumn(key, label, tablehttp.KindText, priority, func(v T) tablehttp.Cell { return tablehttp.Text(value(v)) })
}

func reportMoney[T any](key, label string, priority int, paise func(T) int64) tablehttp.Column[T] { // arch-test:bare-any-generic — a report's row type.
	c := exportColumn(key, label, tablehttp.KindMoney, priority, func(v T) tablehttp.Cell { return tablehttp.Money(paise(v)) })
	c.Total = true
	return c
}

func reportQuantity[T any](key, label string, priority int, n func(T) int64) tablehttp.Column[T] { // arch-test:bare-any-generic — a report's row type.
	c := exportColumn(key, label, tablehttp.KindQuantity, priority, func(v T) tablehttp.Cell { return tablehttp.Quantity(n(v)) })
	c.Total = true
	return c
}

func saleDocLabel(kind string) string { return registerKindLabels[kind] }

func saleCustomer(v query.SaleRow) (string, string) { return v.Doc.CustomerLeadID, v.Doc.CustomerName }
func saleProduct(v query.SaleRow) (string, string)  { return v.ProductID, v.Product }
func saleBatch(v query.SaleRow) (string, string)    { return v.BatchID, v.BatchNumber }

var saleCustomerDimension = tablehttp.Dimension[query.SaleRow]{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: saleCustomer}

var saleProductDimension = tablehttp.Dimension[query.SaleRow]{Key: "product", Label: "Product", IDName: "product_id", Value: saleProduct}

var saleBatchDimension = tablehttp.Dimension[query.SaleRow]{Key: "batch", Label: "Batch", IDName: "batch_id", Value: saleBatch}

func salesLineColumns(int) []tablehttp.Column[query.SaleRow] {
	type row = query.SaleRow
	return []tablehttp.Column[row]{
		exportColumn("date", "Date", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.Day) }),
		reportText("document", "Document", 3, func(v row) string { return saleDocLabel(v.Doc.Kind) }),
		reportText("number", "Number", 1, func(v row) string { return v.Doc.Number }),
		reportText("customer", "Customer", 1, func(v row) string { return v.Doc.CustomerName }),
		reportText("district", "District", 3, func(v row) string { return v.Doc.District }),
		reportText("place_of_supply", "Place of supply", 3, func(v row) string { return v.Doc.PlaceOfSupply }),
		reportText("seller", "Seller", 2, func(v row) string { return v.SellerName }),
		reportText("product", "Product", 1, func(v row) string { return v.Product }),
		reportText("sku", "SKU", 3, func(v row) string { return v.SKU }),
		reportText("hsn", "HSN", 3, func(v row) string { return v.HSN }),
		reportText("scheme", "Scheme", 3, func(v row) string { return v.SchemeName }),
		reportQuantity("quantity", "Quantity", 2, func(v row) int64 { return v.Quantity }),
		reportQuantity("free_quantity", "Free", 3, func(v row) int64 { return v.FreeQuantity }),
		reportQuantity("returned_quantity", "Returned", 3, func(v row) int64 { return v.Returned }),
		reportMoney("taxable", "Taxable value", 2, func(v row) int64 { return v.TaxablePaise }),
		reportMoney("cgst", "CGST", 3, func(v row) int64 { return v.CGSTPaise }),
		reportMoney("sgst", "SGST", 3, func(v row) int64 { return v.SGSTPaise }),
		reportMoney("igst", "IGST", 3, func(v row) int64 { return v.IGSTPaise }),
		reportMoney("total", "Total", 1, func(v row) int64 { return v.TaxablePaise + v.CGSTPaise + v.SGSTPaise + v.IGSTPaise }),
	}
}

func salesBatchColumns(int) []tablehttp.Column[query.SaleRow] {
	type row = query.SaleRow
	return []tablehttp.Column[row]{
		exportColumn("date", "Date", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.Day) }),
		reportText("number", "Number", 1, func(v row) string { return v.Doc.Number }),
		reportText("customer", "Customer", 1, func(v row) string { return v.Doc.CustomerName }),
		reportText("product", "Product", 1, func(v row) string { return v.Product }),
		reportText("batch", "Batch", 1, func(v row) string { return v.BatchNumber }),
		reportText("expiry", "Expiry", 2, func(v row) string { return v.Expiry }),
		reportQuantity("quantity", "Quantity", 1, func(v row) int64 { return v.Quantity }),
		reportQuantity("returned_quantity", "Returned", 2, func(v row) int64 { return v.Returned }),
	}
}

func scheduledDrugColumns(offset int) []tablehttp.Column[query.SaleRow] {
	type row = query.SaleRow
	return append(salesBatchColumns(offset),
		reportText("address", "Address", 2, func(v row) string { return v.Doc.BuyerAddress }),
		reportText("drug_licences", "Drug licence numbers", 1, func(v row) string { return v.Doc.DrugLicences }),
		reportText("manufacturer", "Manufacturer", 2, func(v row) string { return v.Manufacturer }),
		reportText("drug_schedule", "Schedule", 1, func(v row) string { return v.DrugSchedule }),
	)
}

func collectionColumns(int) []tablehttp.Column[query.CollectionRow] {
	type row = query.CollectionRow
	return []tablehttp.Column[row]{
		exportColumn("date", "Date", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.Day) }),
		reportText("number", "Number", 1, func(v row) string { return v.Number }),
		reportText("customer", "Customer", 1, func(v row) string { return v.CustomerName }),
		reportText("method", "Method", 2, func(v row) string { return v.Method }),
		reportMoney("amount", "Amount", 1, func(v row) int64 { return v.AmountPaise }),
		reportMoney("applied", "Applied", 2, func(v row) int64 { return v.AppliedPaise }),
		reportMoney("on_account", "On account", 3, func(v row) int64 { return v.OnAccountPaise }),
		reportMoney("refunded", "Refunded", 3, func(v row) int64 { return v.RefundedPaise }),
		reportText("recorded_by", "Recorded by", 3, func(v row) string { return v.RecordedByName }),
	}
}

func ageingColumns(int) []tablehttp.Column[query.ReceivableView] {
	type row = query.ReceivableView
	bucket := func(key, label string, b receivable.Bucket) tablehttp.Column[row] {
		return reportMoney(key, label, 2, func(v row) int64 {
			if v.Bucket != b {
				return 0
			}
			return v.OutstandingPaise
		})
	}
	return []tablehttp.Column[row]{
		reportText("number", "Number", 1, func(v row) string { return v.InvoiceNumber }),
		reportText("customer", "Customer", 1, func(v row) string { return v.CustomerName }),
		exportColumn("issued", "Issued", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return tablehttp.Date(v.IssuedAt) }),
		exportColumn("due", "Due", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.DueOn) }),
		bucket("not_due", "Not due", receivable.BucketNotDue),
		bucket("days_1_30", "1-30 days", receivable.Bucket1to30),
		bucket("days_31_60", "31-60 days", receivable.Bucket31to60),
		bucket("days_61_90", "61-90 days", receivable.Bucket61to90),
		bucket("over_90", "Over 90 days", receivable.Bucket90Plus),
		reportMoney("outstanding", "Outstanding", 1, func(v row) int64 { return v.OutstandingPaise }),
	}
}

func approvalReportColumns(int) []tablehttp.Column[query.ApprovalReportRow] {
	type row = query.ApprovalReportRow
	discount := string(approval.KindDiscount)
	return []tablehttp.Column[row]{
		exportColumn("date", "Date", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.Day) }),
		reportText("kind", "Kind", 2, func(v row) string { return v.Kind }),
		reportText("customer", "Customer", 1, func(v row) string { return v.CustomerName }),
		reportText("number", "Document", 2, func(v row) string { return v.Document }),
		exportColumn("discount", "Discount asked", tablehttp.KindRate, 1, func(v row) tablehttp.Cell {
			if v.Kind != discount {
				return tablehttp.Cell{}
			}
			return tablehttp.Rate(int(v.Requested))
		}),
		reportMoney("write_off_asked", "Write-off asked", 2, func(v row) int64 {
			if v.Kind == discount {
				return 0
			}
			return v.Requested
		}),
		reportMoney("written_off", "Written off", 1, func(v row) int64 { return v.WrittenOffPaise }),
		reportText("requested_by", "Requested by", 2, func(v row) string { return v.RequestedByName }),
		reportText("decided_by", "Decided by", 2, func(v row) string { return v.DecidedByName }),
		reportText("state", "State", 1, func(v row) string { return v.State }),
	}
}

func chequeBounceColumns(int) []tablehttp.Column[query.ChequeBounceRow] {
	type row = query.ChequeBounceRow
	date := func(key, label string, priority int, value func(row) time.Time) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindDate, priority, func(v row) tablehttp.Cell { return tablehttp.Date(value(v)) })
	}
	return []tablehttp.Column[row]{
		reportText("number", "Cheque number", 1, func(v row) string { return v.ChequeNumber }),
		reportText("customer", "Customer", 1, func(v row) string { return v.CustomerName }),
		reportText("bank", "Bank", 3, func(v row) string { return v.Bank }),
		reportMoney("amount", "Amount", 1, func(v row) int64 { return v.AmountPaise }),
		reportQuantity("presentation", "Presentation", 3, func(v row) int64 { return int64(v.Presentation) }),
		date("memo_date", "Memo received", 1, func(v row) time.Time { return v.MemoOn }),
		reportText("reason", "Reason", 2, func(v row) string { return v.Reason }),
		exportColumn("section_138", "Section 138", tablehttp.KindFlag, 2, func(v row) tablehttp.Cell { return tablehttp.Flag(v.Section138) }),
		date("notice_due", "Notice due by", 1, func(v row) time.Time { return v.NoticeDueBy }),
		date("notice_sent", "Notice sent", 2, func(v row) time.Time { return v.NoticeSentOn }),
		date("settled", "Settled", 3, func(v row) time.Time { return v.SettledOn }),
		date("complaint_filed", "Complaint filed", 3, func(v row) time.Time { return v.ComplaintOn }),
	}
}

func salesLinesReport(log *slog.Logger, a app.Application) tablehttp.Report[query.SaleRow, standardRequest] {
	type row = query.SaleRow
	return standardReport(log, a, salesLinesSpec, standardDef[row]{
		Path: "sales-lines", Name: "Sales lines", Read: permission.IdentityPermissions.Orders.Invoices.Read,
		Columns: salesLineColumns, Load: a.Queries.StandardReports.SaleLines,
		Ref: func(v row) *tablehttp.Ref { return orderRef(v.Doc.OrderID) },
		Dimensions: []tablehttp.Dimension[row]{
			saleCustomerDimension,
			{Key: "seller", Label: "Seller", IDName: "membership_id", Value: func(v row) (string, string) { return v.Doc.SellerID, v.SellerName }},
			{Key: "territory", Label: "District", Value: func(v row) (string, string) { return v.Doc.District, v.Doc.District }},
			{Key: "place_of_supply", Label: "Place of supply", Value: func(v row) (string, string) { return v.Doc.PlaceOfSupply, v.Doc.PlaceOfSupply }},
			saleProductDimension,
			{Key: "hsn", Label: "HSN", Value: func(v row) (string, string) { return v.HSN, v.HSN }},
			{Key: "scheme", Label: "Scheme", IDName: "scheme_id", Value: func(v row) (string, string) { return v.SchemeID, v.SchemeName }},
		},
	})
}

func salesBatchesReport(log *slog.Logger, a app.Application) tablehttp.Report[query.SaleRow, standardRequest] {
	type row = query.SaleRow
	return standardReport(log, a, salesBatchesSpec, standardDef[row]{
		Path: "sales-batches", Name: "Sales by batch", Read: permission.IdentityPermissions.Orders.Invoices.Read,
		Columns: salesBatchColumns, Load: a.Queries.StandardReports.SaleBatches,
		Ref:        func(v row) *tablehttp.Ref { return orderRef(v.Doc.OrderID) },
		Dimensions: []tablehttp.Dimension[row]{saleBatchDimension, saleProductDimension, saleCustomerDimension},
	})
}

func scheduledDrugSalesReport(log *slog.Logger, a app.Application) tablehttp.Report[query.SaleRow, standardRequest] {
	type row = query.SaleRow
	return standardReport(log, a, scheduledDrugSalesSpec, standardDef[row]{
		Path: "scheduled-drug-sales", Name: "Scheduled drug sales", Read: permission.IdentityPermissions.Orders.Invoices.Read,
		Columns: scheduledDrugColumns, Load: a.Queries.StandardReports.ScheduledDrugSales,
		Ref:        func(v row) *tablehttp.Ref { return orderRef(v.Doc.OrderID) },
		Dimensions: []tablehttp.Dimension[row]{saleProductDimension, saleBatchDimension, saleCustomerDimension},
	})
}

func collectionsReport(log *slog.Logger, a app.Application) tablehttp.Report[query.CollectionRow, standardRequest] {
	type row = query.CollectionRow
	return standardReport(log, a, collectionsSpec, standardDef[row]{
		Path: "collections", Name: "Collections", Read: permission.IdentityPermissions.Orders.Payments.Read,
		Columns: collectionColumns, Load: a.Queries.StandardReports.Collections,
		Ref: func(v row) *tablehttp.Ref { return orderRef(v.OrderID) },
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: func(v row) (string, string) { return v.CustomerLeadID, v.CustomerName }},
			{Key: "method", Label: "Method", Value: func(v row) (string, string) { return v.Method, v.Method }},
		},
	})
}

// ageingReport is the open documents issued in the period, in the Due list's own ageing.
func ageingReport(log *slog.Logger, a app.Application) tablehttp.Report[query.ReceivableView, standardRequest] {
	type row = query.ReceivableView
	return standardReport(log, a, ageingSpec, standardDef[row]{
		Path: "receivable-ageings", Name: "Outstanding ageing", Read: permission.IdentityPermissions.Orders.Payments.Read,
		Columns: ageingColumns,
		Load: func(ctx context.Context, q query.StandardReportQuery, limit int) ([]row, error) {
			from, to := q.Period.Period.From, q.Period.Period.To
			// shortcut: the Due list takes no seller filter, add it there when a seller's ageing is asked for
			return a.Queries.ListReceivables.All(ctx, query.ListReceivablesPageQuery{
				TenantID: q.TenantID, Scope: q.Scope, CustomerLeadID: q.CustomerID,
				Issued: listquery.DateRange{From: &from, To: &to},
			}, limit)
		},
		Ref: func(v row) *tablehttp.Ref { return orderRef(v.OrderID) },
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: func(v row) (string, string) { return v.CustomerLeadID, v.CustomerName }},
			{Key: "bucket", Label: "Age", Value: func(v row) (string, string) { return string(v.Bucket), string(v.Bucket) }},
		},
	})
}

func approvalsReport(log *slog.Logger, a app.Application) tablehttp.Report[query.ApprovalReportRow, standardRequest] {
	type row = query.ApprovalReportRow
	return standardReport(log, a, approvalsReportSpec, standardDef[row]{
		Path: "discounts-write-offs", Name: "Discounts and write-offs", Read: permission.IdentityPermissions.Orders.Payments.Read,
		Columns: approvalReportColumns, Load: a.Queries.StandardReports.Approvals,
		Ref: func(v row) *tablehttp.Ref { return orderRef(v.OrderID) },
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: func(v row) (string, string) { return v.CustomerLeadID, v.CustomerName }},
			{Key: "kind", Label: "Kind", Value: func(v row) (string, string) { return v.Kind, v.Kind }},
			{Key: "state", Label: "State", Value: func(v row) (string, string) { return v.State, v.State }},
		},
	})
}

func chequeBouncesReport(log *slog.Logger, a app.Application) tablehttp.Report[query.ChequeBounceRow, standardRequest] {
	type row = query.ChequeBounceRow
	return standardReport(log, a, chequeBouncesSpec, standardDef[row]{
		Path: "cheque-bounces", Name: "Cheque bounces", Read: permission.IdentityPermissions.Orders.Payments.Read,
		Columns: chequeBounceColumns, Load: a.Queries.StandardReports.ChequeBounces,
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: func(v row) (string, string) { return v.CustomerLeadID, v.CustomerName }},
		},
	})
}

// addStandardReportRoutes registers the PBI-34 screens and files: the report view permission and the
// read of the documents the rows come from, plus the export permission for a file.
func addStandardReportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	sales, orders := permission.IdentityPermissions.Reports.Sales, permission.IdentityPermissions.Orders
	view := authn.RequirePermission(verifier, stampValidator, sales.View)
	export := authn.RequirePermission(verifier, stampValidator, sales.Export)
	invoices := authn.RequirePermission(verifier, stampValidator, orders.Invoices.Read)
	payments := authn.RequirePermission(verifier, stampValidator, orders.Payments.Read)

	lines := salesLinesReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/sales-lines", authn.RejectTenantScope(view(invoices(lines.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/sales-lines/export", authn.RejectTenantScope(view(invoices(export(lines.ExportHandler(exporter, requests))))))
	batches := salesBatchesReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/sales-batches", authn.RejectTenantScope(view(invoices(batches.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/sales-batches/export", authn.RejectTenantScope(view(invoices(export(batches.ExportHandler(exporter, requests))))))
	drugs := scheduledDrugSalesReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/scheduled-drug-sales", authn.RejectTenantScope(view(invoices(drugs.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/scheduled-drug-sales/export", authn.RejectTenantScope(view(invoices(export(drugs.ExportHandler(exporter, requests))))))
	collections := collectionsReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/collections", authn.RejectTenantScope(view(payments(collections.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/collections/export", authn.RejectTenantScope(view(payments(export(collections.ExportHandler(exporter, requests))))))
	ageing := ageingReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/receivable-ageings", authn.RejectTenantScope(view(payments(ageing.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/receivable-ageings/export", authn.RejectTenantScope(view(payments(export(ageing.ExportHandler(exporter, requests))))))
	approvals := approvalsReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/discounts-write-offs", authn.RejectTenantScope(view(payments(approvals.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/discounts-write-offs/export", authn.RejectTenantScope(view(payments(export(approvals.ExportHandler(exporter, requests))))))
	bounces := chequeBouncesReport(log, a)
	mux.Handle("GET /api/v1/orders/reports/cheque-bounces", authn.RejectTenantScope(view(payments(bounces.Screen(exporter)))))
	mux.Handle("POST /api/v1/orders/reports/cheque-bounces/export", authn.RejectTenantScope(view(payments(export(bounces.ExportHandler(exporter, requests))))))
}
