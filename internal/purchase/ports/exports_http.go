package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// payablesExportRoute asks for the payables list's file (ADR 0094).
const payablesExportRoute = "POST /api/v1/purchase/payables/export"

// noteExport puts a list export on the request's audit row.
func noteExport(ctx context.Context, o tablehttp.Outcome) {
	authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
}

// payablesExport is the payables list's export: the list's own request and query handler.
func payablesExport(s server) tablehttp.ListExport[query.PayableRow, query.ListPayablesQuery] {
	p := permission.IdentityPermissions.Purchase.Payments
	return tablehttp.ListExport[query.PayableRow, query.ListPayablesQuery]{
		Route: payablesExportRoute, Name: "Payables", Stem: "payables", Permissions: []string{p.Export, p.Read},
		Spec: payablesSpec, Totals: true, Columns: payableExportColumns,
		Note:    noteExport,
		Request: s.payablesRequest,
		Count: func(ctx context.Context, q query.ListPayablesQuery, limit int) (int, error) {
			return s.a.Queries.ListPayables.Count(ctx, q, limit)
		},
		Refusal: func(err error) error {
			switch {
			case errors.Is(err, query.ErrInvalidMissingFilter):
				return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeInvalidMissingFilter, Message: "missing must be bill_number"}
			case errors.Is(err, query.ErrInvalidFilter):
				return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeInvalidFilter, Message: "bucket must be an ageing bucket"}
			}
			return err
		},
		Offset: func(context.Context) (int, error) { return company.BusinessDayOffsetMinutes(), nil },
		Page: func(ctx context.Context, q query.ListPayablesQuery) ([]query.PayableRow, string, error) {
			page, err := s.a.Queries.ListPayables.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

// plainExport completes an export whose pages and count both come from the list's own query handler. Its file has no
// Total row: these lists hold cancelled rows, which a sum must not count.
// shortcut: the count reads the rows; add a SQL count if a list makes exports slow to accept.
func plainExport[T, Q any](x tablehttp.ListExport[T, Q], list interface {
	Handle(context.Context, Q) (pagination.Page[T], error)
}, paging func(*Q) *query.Page) tablehttp.ListExport[T, Q] { // arch-test:bare-any-generic — a list's row and query; both are only handed to the list's own functions.
	x.TextParams, x.Refusal, x.Note = []string{"q"}, exportRefusal, noteExport
	x.Offset = func(context.Context) (int, error) { return company.BusinessDayOffsetMinutes(), nil }
	x.Count = func(ctx context.Context, q Q, limit int) (int, error) {
		paging(&q).PageSize = limit
		page, err := list.Handle(ctx, q)
		return len(page.Items), err
	}
	x.Page = func(ctx context.Context, q Q) ([]T, string, error) {
		page, err := list.Handle(ctx, q)
		if !page.HasMore {
			page.NextCursor = ""
		}
		return page.Items, page.NextCursor, err
	}
	return x
}

// exportRefusal is the list's own refusal, for the export.
func exportRefusal(err error) error {
	if f, ok := refusalFor(err); ok {
		return &tablehttp.Refusal{Status: f.status, Code: f.code, Message: err.Error()}
	}
	return err
}

func supplierPaymentsExport(s server) tablehttp.ListExport[query.PaymentRow, query.ListPaymentsQuery] {
	p := permission.IdentityPermissions.Purchase.Payments
	x := plainExport(tablehttp.ListExport[query.PaymentRow, query.ListPaymentsQuery]{
		Route: "POST /api/v1/purchase/payments/export", Name: "Supplier payments", Stem: "supplier-payments", Permissions: []string{p.Export, p.Read},
		Spec: paymentsSpec, Columns: supplierPaymentExportColumns, Request: s.supplierPaymentsListRequest,
	}, s.a.Queries.ListPayments, nil)
	// The payments walk can stop at its scan budget, so it counts itself.
	x.Count = func(ctx context.Context, q query.ListPaymentsQuery, limit int) (int, error) {
		return s.a.Queries.ListPayments.Count(ctx, q, limit)
	}
	return x
}

func suppliersExport(s server) tablehttp.ListExport[query.SupplierRow, query.ListSuppliersQuery] {
	p := permission.IdentityPermissions.Purchase.Suppliers
	return plainExport(tablehttp.ListExport[query.SupplierRow, query.ListSuppliersQuery]{
		Route: "POST /api/v1/purchase/suppliers/export", Name: "Suppliers", Stem: "suppliers", Permissions: []string{p.Export, p.Read},
		Spec: suppliersSpec, Columns: supplierExportColumns, Request: s.suppliersListRequest,
	}, s.a.Queries.ListSuppliers, func(q *query.ListSuppliersQuery) *query.Page { return &q.Page })
}

func purchaseOrdersExport(s server) tablehttp.ListExport[query.OrderRow, query.ListOrdersQuery] {
	p := permission.IdentityPermissions.Purchase.Orders
	return plainExport(tablehttp.ListExport[query.OrderRow, query.ListOrdersQuery]{
		Route: "POST /api/v1/purchase/orders/export", Name: "Purchase orders", Stem: "purchase-orders", Permissions: []string{p.Export, p.Read},
		Spec: purchaseOrdersSpec, Columns: purchaseOrderExportColumns, Request: s.purchaseOrdersListRequest,
	}, s.a.Queries.ListOrders, func(q *query.ListOrdersQuery) *query.Page { return &q.Page })
}

func goodsReceiptsExport(s server) tablehttp.ListExport[query.ReceiptRow, query.ListReceiptsQuery] {
	p := permission.IdentityPermissions.Purchase.Orders
	return plainExport(tablehttp.ListExport[query.ReceiptRow, query.ListReceiptsQuery]{
		Route: "POST /api/v1/purchase/goods-receipts/export", Name: "Goods receipts", Stem: "goods-receipts", Permissions: []string{p.Export, p.Read},
		Spec: goodsReceiptsSpec, Columns: goodsReceiptExportColumns, Request: s.goodsReceiptsListRequest,
	}, s.a.Queries.ListReceipts, func(q *query.ListReceiptsQuery) *query.Page { return &q.Page })
}

func billsExport(s server) tablehttp.ListExport[query.BillRow, query.ListBillsQuery] {
	p := permission.IdentityPermissions.Purchase.Bills
	return plainExport(tablehttp.ListExport[query.BillRow, query.ListBillsQuery]{
		Route: "POST /api/v1/purchase/bills/export", Name: "Purchase bills", Stem: "purchase-bills", Permissions: []string{p.Export, p.Read},
		Spec: billsSpec, Columns: billExportColumns, Request: s.billsListRequest,
	}, s.a.Queries.ListBills, func(q *query.ListBillsQuery) *query.Page { return &q.Page })
}

func debitNotesExport(s server) tablehttp.ListExport[query.DebitNoteRow, query.ListDebitNotesQuery] {
	p := permission.IdentityPermissions.Purchase.Bills
	return plainExport(tablehttp.ListExport[query.DebitNoteRow, query.ListDebitNotesQuery]{
		Route: "POST /api/v1/purchase/debit-notes/export", Name: "Debit notes", Stem: "debit-notes", Permissions: []string{p.Export, p.Read},
		Spec: debitNotesSpec, Columns: debitNoteExportColumns, Request: s.debitNotesListRequest,
	}, s.a.Queries.ListDebitNotes, func(q *query.ListDebitNotesQuery) *query.Page { return &q.Page })
}

func materialsExport(s server) tablehttp.ListExport[query.MaterialRow, query.ListMaterialsQuery] {
	p := permission.IdentityPermissions.Purchase.Materials
	return plainExport(tablehttp.ListExport[query.MaterialRow, query.ListMaterialsQuery]{
		Route: "POST /api/v1/purchase/materials/export", Name: "Materials", Stem: "materials", Permissions: []string{p.Export, p.Read},
		Spec: materialsSpec, Columns: materialExportColumns, Request: s.materialsListRequest,
	}, s.a.Queries.ListMaterials, func(q *query.ListMaterialsQuery) *query.Page { return &q.Page })
}

func jobWorkChallansExport(s server) tablehttp.ListExport[query.ChallanRow, query.ListChallansQuery] {
	p := permission.IdentityPermissions.Purchase.JobWork
	return plainExport(tablehttp.ListExport[query.ChallanRow, query.ListChallansQuery]{
		Route: "POST /api/v1/purchase/job-work-challans/export", Name: "Job-work challans", Stem: "job-work-challans", Permissions: []string{p.Export, p.Read},
		Spec: jobWorkChallansSpec, Columns: challanExportColumns, Request: s.jobWorkChallansListRequest,
	}, s.a.Queries.ListChallans, func(q *query.ListChallansQuery) *query.Page { return &q.Page })
}

// addExportRoutes registers the list exports: each needs the list's read permission and its export one.
func addExportRoutes(mux *http.ServeMux, s server, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	perms := permission.IdentityPermissions.Purchase
	mux.Handle("POST /api/v1/purchase/payables/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Payments.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Payments.Export)(payablesExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/suppliers/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Suppliers.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Suppliers.Export)(suppliersExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/orders/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Orders.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Orders.Export)(purchaseOrdersExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/goods-receipts/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Orders.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Orders.Export)(goodsReceiptsExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/bills/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Bills.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Bills.Export)(billsExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/debit-notes/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Bills.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Bills.Export)(debitNotesExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/materials/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Materials.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Materials.Export)(materialsExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/job-work-challans/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.JobWork.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.JobWork.Export)(jobWorkChallansExport(s).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/purchase/payments/export", authn.RejectTenantScope(authn.RequirePermission(verifier, stampValidator, perms.Payments.Read)(
		authn.RequirePermission(verifier, stampValidator, perms.Payments.Export)(supplierPaymentsExport(s).Handler(exporter, requests)))))
}

// ExportBuilders are the builders of the purchase lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	s := server{log: log, a: a, exporter: exporter}
	return append(reportBuilders(s), payablesExport(s).Builder(exporter),
		suppliersExport(s).Builder(exporter),
		purchaseOrdersExport(s).Builder(exporter),
		goodsReceiptsExport(s).Builder(exporter),
		billsExport(s).Builder(exporter),
		debitNotesExport(s).Builder(exporter),
		materialsExport(s).Builder(exporter),
		jobWorkChallansExport(s).Builder(exporter),
		supplierPaymentsExport(s).Builder(exporter),
	)
}
