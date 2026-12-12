package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The bulk import routes this module serves (design 2026-12-12 §4.9); [AddBulkRoutes] registers each by a
// literal pattern, which the route gates scan.
const (
	suppliersBulkPath       = "/api/v1/purchase/suppliers/bulk"
	openingPayablesBulkPath = "/api/v1/purchase/opening-payables/bulk"
)

// AddBulkRoutes registers the supplier imports ([BulkRoutes]; workbook importer, ADR 0081) over the
// company's bulk budget, which the route spends once per dry run or commit after the chunk's start is
// checked; each served once the composition root wired its command (an unwired Purchase serves no such
// route):
//
//	POST /api/v1/purchase/suppliers/bulk         one chunk of the Suppliers sheet, row by row
//	POST /api/v1/purchase/opening-payables/bulk  one chunk of a supplier's open bills, row by row
//	POST /api/v1/purchase/suppliers/bulk/retry          land one held row of the suppliers kind again
//	POST /api/v1/purchase/opening-payables/bulk/retry   land one held row of the opening_payables kind again
//
// Gate: purchase.suppliers.import for both (the opening payables are the suppliers' second sheet). LeadKart
// staff import through an impersonation session (preflight H1); under the operator's X-Tenant-Id scope the
// routes are read only, as every Purchase write.
func AddBulkRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter, verifier authn.Verifier, validator authn.StampValidator) {
	if budget == nil {
		panic("purchase ports: AddBulkRoutes budget required")
	}
	imp := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Suppliers.Import)
	if h := a.Commands.ImportSuppliers; h != nil {
		mux.Handle("POST /api/v1/purchase/suppliers/bulk", imp(handleImportSuppliers(log, h, budget)))
		mux.Handle("POST /api/v1/purchase/suppliers/bulk/retry", imp(handleRetry(log, retrySuppliersWhat, retrySuppliers(h))))
	}
	if h := a.Commands.ImportOpeningPayables; h != nil {
		mux.Handle("POST /api/v1/purchase/opening-payables/bulk", imp(handleImportOpeningPayables(log, h, budget)))
		mux.Handle("POST /api/v1/purchase/opening-payables/bulk/retry", imp(handleRetry(log, retryOpeningPayablesWhat, retryOpeningPayables(h))))
	}
}

// handleImportSuppliers is POST /api/v1/purchase/suppliers/bulk: the per-row landing contract
// (bulkimporthttp.Handler). A dry run may leave import_id out (Go mints it) and answers every row's state,
// writing nothing; a commit (with X-Command-Id) lands its created and incomplete suppliers and holds its
// to-fix rows in the Import inbox, and answers the same 200 {import_id, results}.
func handleImportSuppliers(log *slog.Logger, h *command.ImportSuppliersHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "purchase: import suppliers", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportSupplierRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportSuppliersCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// handleImportOpeningPayables is POST /api/v1/purchase/opening-payables/bulk: the same landing contract
// for a supplier's open bills.
func handleImportOpeningPayables(log *slog.Logger, h *command.ImportOpeningPayableRowsHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "purchase: import opening payables", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportOpeningPayableRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportOpeningPayableRowsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// BulkRoutes are the bulk import routes this module serves: cmd/api composes every module's into the
// idempotency middleware's oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{
		{Kind: bulkimport.KindSuppliers, Path: suppliersBulkPath},
		{Kind: bulkimport.KindOpeningPayables, Path: openingPayablesBulkPath},
	}
}
