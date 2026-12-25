package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// The POST routes that ask for the medicine list's and the batch register's files (ADR 0094).
const (
	productsExportRoute = "POST /api/v1/inventory/products/export"
	batchesExportRoute  = "POST /api/v1/inventory/batches/export"
)

// noteExport records an ask of either list.
func noteExport(ctx context.Context, o tablehttp.Outcome) {
	authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
}

// callerCompany is the company an export's request parser reads; the list routes have already checked it.
func callerCompany(w http.ResponseWriter, r *http.Request) (tenancy.ID, bool) {
	tid, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
	}
	return tenancy.ID(tid), ok
}

// companyOffset reads the asking company's clock in the build job.
func companyOffset(of func(context.Context, tenancy.ID) (int, error)) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		tid, _, ok := authn.ExportCaller(ctx)
		if !ok {
			return 0, errors.New("the ask has no caller")
		}
		return of(ctx, tid)
	}
}

// productsExport is the medicine list's export: the list's own request and query handler.
func productsExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.ProductView, query.ListProductsPageQuery] {
	p := permission.IdentityPermissions.Inventory.Catalog
	return tablehttp.ListExport[query.ProductView, query.ListProductsPageQuery]{
		Route: productsExportRoute, Name: "Medicines", Stem: "medicines", Permissions: []string{p.Export, p.Read},
		Spec: productListSpec, TextParams: []string{"search", "category", "dosage_form", "manufacturer"},
		Columns: productExportColumns, Note: noteExport,
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListProductsPageQuery, bool) {
			tid, ok := callerCompany(w, r)
			if !ok {
				return query.ListProductsPageQuery{}, false
			}
			return parseProductListQuery(w, log, r, tid)
		},
		Count:  a.Queries.ListProductsPage.Count,
		Offset: companyOffset(a.Queries.ListProductsPage.CompanyOffsetMinutes),
		Page: func(ctx context.Context, q query.ListProductsPageQuery) ([]query.ProductView, string, error) {
			page, err := a.Queries.ListProductsPage.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

// batchesExport is the batch register's export. What the company paid is left out unless the caller
// reads purchase bills, as [batchViewToDto] does.
func batchesExport(log *slog.Logger, a app.Application) tablehttp.ListExport[query.RegisterBatchView, query.ListBatchRegisterQuery] {
	p := permission.IdentityPermissions.Inventory.Stock
	return tablehttp.ListExport[query.RegisterBatchView, query.ListBatchRegisterQuery]{
		Route: batchesExportRoute, Name: "Batches", Stem: "batches", Permissions: []string{p.Export, p.Read},
		IfHeld: []string{permission.IdentityPermissions.Purchase.Bills.Read},
		Spec:   batchRegisterSpec, TextParams: []string{"q", "maker"}, Totals: true,
		Columns: batchExportColumns, Note: noteExport,
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListBatchRegisterQuery, bool) {
			tid, ok := callerCompany(w, r)
			if !ok {
				return query.ListBatchRegisterQuery{}, false
			}
			return parseBatchRegisterQuery(w, log, r, tid)
		},
		Count:  a.Queries.ListBatchRegister.Count,
		Offset: companyOffset(a.Queries.ListBatchRegister.CompanyOffsetMinutes),
		Page: func(ctx context.Context, q query.ListBatchRegisterQuery) ([]query.RegisterBatchView, string, error) {
			page, err := a.Queries.ListBatchRegister.Handle(ctx, q)
			if !authn.Satisfies(ctx, permission.IdentityPermissions.Purchase.Bills.Read) {
				for i := range page.Items {
					page.Items[i].PurchasePricePaise = nil
				}
			}
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

// addExportRoutes registers the export routes: each list's read permission and its export one.
func addExportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	catalog, stock := permission.IdentityPermissions.Inventory.Catalog, permission.IdentityPermissions.Inventory.Stock
	mux.Handle("POST /api/v1/inventory/products/export", authn.RejectTenantScope(
		authn.RequirePermission(verifier, stampValidator, catalog.Read)(authn.RequirePermission(verifier, stampValidator, catalog.Export)(
			productsExport(log, a).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/inventory/batches/export", authn.RejectTenantScope(
		authn.RequirePermission(verifier, stampValidator, stock.Read)(authn.RequirePermission(verifier, stampValidator, stock.Export)(
			batchesExport(log, a).Handler(exporter, requests)))))
}

// ExportBuilders are the builders of the inventory lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	out := []tablehttp.Builder{productsExport(log, a).Builder(exporter), batchesExport(log, a).Builder(exporter)}
	for _, report := range stockReports(log, a) {
		out = append(out, report.Builder(exporter))
	}
	return out
}
