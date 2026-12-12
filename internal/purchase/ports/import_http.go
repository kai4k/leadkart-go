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
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// importRoutes registers the supplier import (workbook importer, ADR 0081), once the composition root
// wired it (its ledger and budget; an unwired Purchase serves no such route):
//
//	POST /api/v1/purchase/suppliers/bulk   one chunk of the Suppliers sheet, row by row
//
// Gate: purchase.suppliers.import. LeadKart staff import through an impersonation session (preflight
// H1); under the operator's X-Tenant-Id scope the route is read only, as every Purchase write.
func (s server) importRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	if s.a.Commands.ImportSuppliers == nil {
		return
	}
	imp := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Suppliers.Import)
	mux.Handle("POST /api/v1/purchase/suppliers/bulk", imp(handleImportSuppliers(s.log, s.a.Commands.ImportSuppliers)))
}

// handleImportSuppliers is POST /api/v1/purchase/suppliers/bulk: the per-row landing contract
// (bulkimporthttp.Handler). A dry run may leave import_id out (Go mints it) and answers every row's state,
// writing nothing; a commit (with X-Command-Id) lands its created and incomplete suppliers and holds its
// to-fix rows in the Import inbox, and answers the same 200 {import_id, results}.
func handleImportSuppliers(log *slog.Logger, h *command.ImportSuppliersHandler) http.Handler {
	return bulkimporthttp.Handler(log, "purchase: import suppliers", authn.ImportCaller,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportSupplierRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportSuppliersCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// BulkRoutes are the bulk import routes this module serves (design 2026-12-12 §4.9): cmd/api composes
// every module's into the idempotency middleware's oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{{Kind: bulkimport.KindSuppliers, Path: "/api/v1/purchase/suppliers/bulk"}}
}
