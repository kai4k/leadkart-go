package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// The POST routes that ask for a list's file (ADR 0094).
const (
	ordersExportRoute           = "POST /api/v1/orders/orders/export"
	receivablesExportRoute      = "POST /api/v1/orders/receivables/export"
	customerAccountsExportRoute = "POST /api/v1/orders/customer-accounts/export"
	invoicesExportRoute         = "POST /api/v1/orders/invoices/export"
)

// listExport fills what every orders export shares: the caller's audit row and company clock.
func listExport[T, Q any](a app.Application, x tablehttp.ListExport[T, Q]) tablehttp.ListExport[T, Q] { // arch-test:bare-any-generic — passed through to tablehttp.
	x.Note = func(ctx context.Context, o tablehttp.Outcome) {
		authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
	}
	x.Refusal = exportRefusal
	// Every orders list is cut to the lead scope, so a file built wider is not served after the scope shrinks.
	scope := permission.IdentityPermissions.Orders.Orders
	x.IfHeld = []string{scope.ReadAll, scope.ReadTeam}
	x.Offset = func(ctx context.Context) (int, error) {
		tid, _, ok := authn.ExportCaller(ctx)
		if !ok {
			return 0, errors.New("the ask has no caller")
		}
		return a.Queries.ListOrdersPage.CompanyOffsetMinutes(ctx, tid)
	}
	return x
}

func ordersExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.OrderView, query.ListOrdersPageQuery] {
	p := permission.IdentityPermissions.Orders.Orders
	return listExport(a, tablehttp.ListExport[query.OrderView, query.ListOrdersPageQuery]{
		Route: ordersExportRoute, Name: "Orders", Stem: "orders", Permissions: []string{p.Export, p.Read},
		Spec: ordersSpec, TextParams: []string{"customer", "number"}, Columns: orderExportColumns,
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListOrdersPageQuery, bool) {
			return ordersListRequest(w, r, log, a)
		},
		Count: a.Queries.ListOrdersPage.Count,
		Page: func(ctx context.Context, q query.ListOrdersPageQuery) ([]query.OrderView, string, error) {
			page, err := a.Queries.ListOrdersPage.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	})
}

func receivablesExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.ReceivableView, query.ListReceivablesPageQuery] {
	p := permission.IdentityPermissions.Orders.Payments
	return listExport(a, tablehttp.ListExport[query.ReceivableView, query.ListReceivablesPageQuery]{
		Route: receivablesExportRoute, Name: "Due", Stem: "due", Permissions: []string{p.Export, p.Read},
		Spec: receivablesSpec, TextParams: []string{"customer", "number"}, Columns: receivableExportColumns,
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListReceivablesPageQuery, bool) {
			return receivablesListRequest(w, r, log, a)
		},
		Count: a.Queries.ListReceivables.Count,
		Page: func(ctx context.Context, q query.ListReceivablesPageQuery) ([]query.ReceivableView, string, error) {
			page, err := a.Queries.ListReceivables.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	})
}

func customerAccountsExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.CustomerAccountRow, query.ListCustomerAccountsQuery] {
	p := permission.IdentityPermissions.Orders.Payments
	return listExport(a, tablehttp.ListExport[query.CustomerAccountRow, query.ListCustomerAccountsQuery]{
		Route: customerAccountsExportRoute, Name: "Customers", Stem: "customers", Permissions: []string{p.Export, p.Read},
		Spec: customersSpec, TextParams: []string{"customer", "phone", "gstin"}, Columns: customerAccountExportColumns,
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListCustomerAccountsQuery, bool) {
			return customerAccountsListRequest(w, r, log, a)
		},
		Count: a.Queries.ListCustomerAccounts.Count,
		Page: func(ctx context.Context, q query.ListCustomerAccountsQuery) ([]query.CustomerAccountRow, string, error) {
			page, err := a.Queries.ListCustomerAccounts.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	})
}

func invoicesExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.InvoiceRowView, query.ListInvoicesPageQuery] {
	p := permission.IdentityPermissions.Orders.Invoices
	return listExport(a, tablehttp.ListExport[query.InvoiceRowView, query.ListInvoicesPageQuery]{
		Route: invoicesExportRoute, Name: "Invoices", Stem: "invoices", Permissions: []string{p.Export, p.Read},
		Spec: invoicesSpec, TextParams: []string{"customer", "number"}, Columns: invoiceExportColumns,
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListInvoicesPageQuery, bool) {
			return invoicesListRequest(w, r, log, a)
		},
		Count: a.Queries.ListInvoices.Count,
		Page: func(ctx context.Context, q query.ListInvoicesPageQuery) ([]query.InvoiceRowView, string, error) {
			page, err := a.Queries.ListInvoices.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	})
}

// addExportRoutes registers the four lists' export routes: the list's read permission and its export one.
func addExportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Orders
	orderRead := authn.RequirePermission(verifier, stampValidator, p.Orders.Read)
	orderExport := authn.RequirePermission(verifier, stampValidator, p.Orders.Export)
	paymentRead := authn.RequirePermission(verifier, stampValidator, p.Payments.Read)
	paymentExport := authn.RequirePermission(verifier, stampValidator, p.Payments.Export)

	invoiceRead := authn.RequirePermission(verifier, stampValidator, p.Invoices.Read)
	invoiceExport := authn.RequirePermission(verifier, stampValidator, p.Invoices.Export)

	mux.Handle("POST /api/v1/orders/invoices/export",
		authn.RejectTenantScope(invoiceRead(invoiceExport(invoicesExport(log, a).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/orders/orders/export",
		authn.RejectTenantScope(orderRead(orderExport(ordersExport(log, a).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/orders/receivables/export",
		authn.RejectTenantScope(paymentRead(paymentExport(receivablesExport(log, a).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/orders/customer-accounts/export",
		authn.RejectTenantScope(paymentRead(paymentExport(customerAccountsExport(log, a).Handler(exporter, requests)))))
}

// ExportBuilders are the builders of the four lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{
		ordersExport(log, a).Builder(exporter),
		receivablesExport(log, a).Builder(exporter),
		customerAccountsExport(log, a).Builder(exporter),
		invoicesExport(log, a).Builder(exporter),
	}
}

// exportRefusal answers the refusals the list's handler gives, which its count can hit too.
func exportRefusal(err error) error {
	switch {
	case errors.Is(err, query.ErrCustomerSearchTooBroad):
		return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeCustomerQueryTooBroad, Message: "that name matches too many customers: type more of it"}
	case errors.Is(err, query.ErrInvalidMissingFilter):
		return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeInvalidMissingFilter, Message: "missing must be bill_number"}
	}
	return err
}
