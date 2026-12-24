package ports

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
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
)

// listExport is one list's export: the list's own request and query handler, read page by page.
type listExport[T, Q any] struct { // arch-test:bare-any-generic — T is a list's row view and Q its query; neither is inspected.
	route, name, stem string
	permissions       []string
	textParams        []string
	columns           func(offsetMinutes int) []tablehttp.Column[T]
	request           func(http.ResponseWriter, *http.Request, *slog.Logger, app.Application) (Q, bool)
	count             func(context.Context, app.Application, Q, int) (int, error)
	page              func(context.Context, app.Application, Q) (items []T, next string, err error)
}

func ordersExport() listExport[query.OrderView, query.ListOrdersPageQuery] {
	p := permission.IdentityPermissions.Orders.Orders
	return listExport[query.OrderView, query.ListOrdersPageQuery]{
		route: ordersExportRoute, name: "Orders", stem: "orders", permissions: []string{p.Export, p.Read},
		textParams: []string{"customer", "number"}, columns: orderExportColumns, request: ordersListRequest,
		count: func(ctx context.Context, a app.Application, q query.ListOrdersPageQuery, limit int) (int, error) {
			return a.Queries.ListOrdersPage.Count(ctx, q, limit)
		},
		page: func(ctx context.Context, a app.Application, q query.ListOrdersPageQuery) ([]query.OrderView, string, error) {
			page, err := a.Queries.ListOrdersPage.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

func receivablesExport() listExport[query.ReceivableView, query.ListReceivablesPageQuery] {
	p := permission.IdentityPermissions.Orders.Payments
	return listExport[query.ReceivableView, query.ListReceivablesPageQuery]{
		route: receivablesExportRoute, name: "Due", stem: "due", permissions: []string{p.Export, p.Read},
		textParams: []string{"customer", "number"}, columns: receivableExportColumns, request: receivablesListRequest,
		count: func(ctx context.Context, a app.Application, q query.ListReceivablesPageQuery, limit int) (int, error) {
			return a.Queries.ListReceivables.Count(ctx, q, limit)
		},
		page: func(ctx context.Context, a app.Application, q query.ListReceivablesPageQuery) ([]query.ReceivableView, string, error) {
			page, err := a.Queries.ListReceivables.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

func customerAccountsExport() listExport[query.CustomerAccountRow, query.ListCustomerAccountsQuery] {
	p := permission.IdentityPermissions.Orders.Payments
	return listExport[query.CustomerAccountRow, query.ListCustomerAccountsQuery]{
		route: customerAccountsExportRoute, name: "Customers", stem: "customers", permissions: []string{p.Export, p.Read},
		textParams: []string{"customer", "phone", "gstin"}, columns: customerAccountExportColumns, request: customerAccountsListRequest,
		count: func(ctx context.Context, a app.Application, q query.ListCustomerAccountsQuery, limit int) (int, error) {
			return a.Queries.ListCustomerAccounts.Count(ctx, q, limit)
		},
		page: func(ctx context.Context, a app.Application, q query.ListCustomerAccountsQuery) ([]query.CustomerAccountRow, string, error) {
			page, err := a.Queries.ListCustomerAccounts.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

// addExportRoutes registers the three lists' export routes: the list's read permission and its export one.
func addExportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Orders
	orderRead := authn.RequirePermission(verifier, stampValidator, p.Orders.Read)
	orderExport := authn.RequirePermission(verifier, stampValidator, p.Orders.Export)
	paymentRead := authn.RequirePermission(verifier, stampValidator, p.Payments.Read)
	paymentExport := authn.RequirePermission(verifier, stampValidator, p.Payments.Export)

	mux.Handle("POST /api/v1/orders/orders/export",
		authn.RejectTenantScope(orderRead(orderExport(ordersExport().accept(ordersSpec, log, a, exporter, requests)))))
	mux.Handle("POST /api/v1/orders/receivables/export",
		authn.RejectTenantScope(paymentRead(paymentExport(receivablesExport().accept(receivablesSpec, log, a, exporter, requests)))))
	mux.Handle("POST /api/v1/orders/customer-accounts/export",
		authn.RejectTenantScope(paymentRead(paymentExport(customerAccountsExport().accept(customersSpec, log, a, exporter, requests)))))
}

// ExportBuilders are the builders of the three lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{
		ordersExport().builder(ordersSpec, log, a, exporter),
		receivablesExport().builder(receivablesSpec, log, a, exporter),
		customerAccountsExport().builder(customersSpec, log, a, exporter),
	}
}

// accept records an ask; a list the file could not hold, or a filter the list refuses, is refused now.
func (x listExport[T, Q]) accept(spec *listquery.ListSpec, log *slog.Logger, a app.Application, exporter *tablehttp.Exporter, requests tablehttp.Requester) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note := func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
		}
		list, ok := x.request(w, r, log, a)
		if !ok {
			note(r.Context(), tablehttp.Outcome{Format: tablehttp.FormatCSV, Params: tablehttp.AuditParams(r.URL.Query(), spec, x.textParams), Refused: true})
			return
		}
		exporter.Accept(w, r, requests, tablehttp.AcceptSpec{
			Route: x.route, Name: x.name, Formats: []tablehttp.Format{tablehttp.FormatCSV, tablehttp.FormatXLSX},
			List: spec, TextParams: x.textParams, Note: note,
			Probe: func(ctx context.Context, limit int) (int, error) {
				n, err := x.count(ctx, a, list, limit)
				return n, exportRefusal(err)
			},
		})
	})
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

func (x listExport[T, Q]) builder(spec *listquery.ListSpec, log *slog.Logger, a app.Application, exporter *tablehttp.Exporter) tablehttp.Builder {
	return tablehttp.Builder{
		Name: x.name, Route: x.route, Permissions: x.permissions,
		Build: func(ctx context.Context, format tablehttp.Format, q url.Values, w io.Writer) (tablehttp.Built, error) {
			tid, _, ok := authn.ExportCaller(ctx)
			if !ok {
				return tablehttp.Built{}, fmt.Errorf("%s export: the ask has no caller", x.stem)
			}
			offset, err := a.Queries.ListOrdersPage.CompanyOffsetMinutes(ctx, tid)
			if err != nil {
				return tablehttp.Built{}, fmt.Errorf("%s export: %w", x.stem, err)
			}
			rows, err := tablehttp.WriteList(ctx, w, format, tablehttp.Export[T]{
				Stem: x.stem, Sheet: x.name, List: spec, Columns: x.columns(offset), TextParams: x.textParams,
			}, x.walk(log, a, q))
			if err != nil {
				return tablehttp.Built{}, fmt.Errorf("%s export: %w", x.stem, err)
			}
			return tablehttp.Built{FileName: exporter.FileName(x.stem, format, offset), ContentType: tablehttp.ContentType(format), Rows: rows}, nil
		},
	}
}

// walk reads the stored ask's list to its end through the list's own request, so the file holds what
// the list shows that member.
func (x listExport[T, Q]) walk(log *slog.Logger, a app.Application, asked url.Values) tablehttp.Walk[T] {
	return func(ctx context.Context, yield func(T) bool) error {
		q := maps.Clone(asked)
		q.Del("cursor")
		q.Set("page_size", strconv.Itoa(tablehttp.ExportPageSize))
		for {
			r, err := http.NewRequestWithContext(ctx, http.MethodGet, "/?"+q.Encode(), nil)
			if err != nil {
				return fmt.Errorf("list request: %w", err)
			}
			list, ok := x.request(discardResponse{}, r, log, a)
			if !ok {
				return errors.New("the stored ask no longer reads as a list request")
			}
			items, next, err := x.page(ctx, a, list)
			if err != nil {
				return err
			}
			for _, v := range items {
				if !yield(v) {
					return nil
				}
			}
			if next == "" {
				return nil
			}
			q.Set("cursor", next)
		}
	}
}

// discardResponse takes the problem a list's request parser writes: the job has nobody to answer.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}
