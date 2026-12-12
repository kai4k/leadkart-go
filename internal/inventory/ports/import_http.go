package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// handleImportProducts is POST /api/v1/inventory/products/bulk: one chunk (at most
// bulkimport.MaxRows rows) of a products import into the caller's company, landed row by row (ADR
// 0081, bulkimporthttp.Handler). 200 answers every row's state (created, incomplete, already_there, to_fix)
// with its record id on a commit. A commit must carry X-Command-Id (400 import_command_id_required);
// 409 import_conflict when the company changed under it; 429 when the company's import budget is spent.
func handleImportProducts(log *slog.Logger, h *command.ImportProductsHandler) http.Handler {
	return bulkimporthttp.Handler(log, "import products", authn.ImportCaller,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportProductRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportProductsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// handleImportBatches is POST /api/v1/inventory/batches/bulk: one chunk of a batches import, as
// [handleImportProducts]; a batch's opening stock is posted with it.
func handleImportBatches(log *slog.Logger, h *command.ImportBatchesHandler) http.Handler {
	return bulkimporthttp.Handler(log, "import batches", authn.ImportCaller,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportBatchRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportBatchesCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// BulkRoutes are the bulk import routes this module serves (design 2026-12-12 §4.9): cmd/api composes
// every module's into the idempotency middleware's oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{
		{Kind: bulkimport.KindProducts, Path: "/api/v1/inventory/products/bulk"},
		{Kind: bulkimport.KindBatches, Path: "/api/v1/inventory/batches/bulk"},
	}
}
