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
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// handleImportCustomerAccounts is POST /api/v1/orders/customer-accounts/bulk: one chunk (at most
// bulkimport.MaxRows rows) of the workbook's Customers sheet, landed row by row (ADR 0081,
// bulkimporthttp.Handler). A dry run (import_id optional: Go mints it) answers every row's state and writes
// nothing; a commit (X-Command-Id required) writes the created and incomplete customers (CRM leads,
// converted, source imported, and an account when the row sets credit terms or a limit) and holds the
// to-fix rows in the Import inbox. Both answer 200 {import_id, results}. The author is the importing
// member, or the operator of an impersonation session (ADR 0076).
func handleImportCustomerAccounts(log *slog.Logger, h *command.ImportCustomerAccountsHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "import customer accounts", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportCustomerRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportCustomerAccountsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// handleImportOpeningBills is POST /api/v1/orders/opening-bills/bulk: one chunk of the workbook's Open
// bills sheet, landed row by row (ADR 0081), answered as the customers' chunk is. A commit posts each
// customer's open bill or opening difference as an opening receivable and each supplier's as a
// Purchase opening payable, once per source key, and holds the to-fix rows in the Import inbox.
func handleImportOpeningBills(log *slog.Logger, h *command.ImportOpeningBillsHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "import opening bills", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportOpeningBillRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportOpeningBillsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// BulkRoutes are the bulk import routes this module serves (design 2026-12-12 §4.9): cmd/api composes
// every module's into the idempotency middleware's oversize answer. The Open bills sheet's customer
// bills still land through the opening-bills route (until O3), keyed to opening_receivables.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{
		{Kind: bulkimport.KindCustomerAccounts, Path: "/api/v1/orders/customer-accounts/bulk"},
		{Kind: bulkimport.KindOpeningReceivables, Path: "/api/v1/orders/opening-bills/bulk"},
	}
}

// AddBulkRoutes registers the workbook importer's Orders kinds ([BulkRoutes], ADR 0081) over the
// company's bulk budget, which each route spends once per dry run or commit after the chunk's start is
// checked. The Customers sheet lands customers with their credit accounts, row by row; the Open bills
// sheet customers' and suppliers' open bills, under the same permission (a customer's balance is the
// customer import's). Each is served only once the composition root wired its command (its ledger).
func AddBulkRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if budget == nil {
		panic("orders ports: AddBulkRoutes budget required")
	}
	customersImport := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Orders.Customers.Import)
	if a.Commands.ImportCustomerAccounts != nil {
		mux.Handle("POST /api/v1/orders/customer-accounts/bulk", customersImport(handleImportCustomerAccounts(log, a.Commands.ImportCustomerAccounts, budget)))
	}
	if a.Commands.ImportOpeningBills != nil {
		mux.Handle("POST /api/v1/orders/opening-bills/bulk", customersImport(handleImportOpeningBills(log, a.Commands.ImportOpeningBills, budget)))
	}
}
