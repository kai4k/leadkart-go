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
// nothing; a commit (X-Command-Id required) writes each landed row as its CRM customer's credit account
// (a customer not landed yet leaves the row to fix) and holds the to-fix rows in the Import inbox. Both answer 200 {import_id, results}. The author is the importing
// member, or the operator of an impersonation session (ADR 0076).
func handleImportCustomerAccounts(log *slog.Logger, h *command.ImportCustomerAccountsHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "import customer accounts", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportCustomerAccountRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportCustomerAccountsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// handleImportOpeningReceivables is POST /api/v1/orders/opening-receivables/bulk: one chunk of the
// workbook's Open bills sheet, the customers' rows, landed row by row (ADR 0081), answered as the
// customers' chunk is. A commit posts each customer's open bill or opening difference as an opening
// receivable, once per source key, and holds the to-fix rows in the Import inbox. A supplier's row is
// Purchase's kind, not this one's.
func handleImportOpeningReceivables(log *slog.Logger, h *command.ImportOpeningReceivablesHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "import opening receivables", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportOpeningReceivableRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportOpeningReceivablesCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// BulkRoutes are the bulk import routes this module serves (design 2026-12-12 §4.9): cmd/api composes
// every module's into the idempotency middleware's oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{
		{Kind: bulkimport.KindCustomerAccounts, Path: "/api/v1/orders/customer-accounts/bulk"},
		{Kind: bulkimport.KindOpeningReceivables, Path: "/api/v1/orders/opening-receivables/bulk"},
	}
}

// AddBulkRoutes registers the workbook importer's Orders kinds ([BulkRoutes], ADR 0081) over the
// company's bulk budget, which each route spends once per dry run or commit after the chunk's start is
// checked. The Customers sheet's second landing is the customers' credit accounts; the Open bills
// sheet's customer rows their opening receivables, under the same permission (a customer's balance is
// the customer import's). Each is served only once the composition root wired its command.
func AddBulkRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if budget == nil {
		panic("orders ports: AddBulkRoutes budget required")
	}
	customersImport := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Orders.Customers.Import)
	if a.Commands.ImportCustomerAccounts != nil {
		mux.Handle("POST /api/v1/orders/customer-accounts/bulk", customersImport(handleImportCustomerAccounts(log, a.Commands.ImportCustomerAccounts, budget)))
		mux.Handle("POST /api/v1/orders/customer-accounts/bulk/retry", customersImport(handleRetryCustomerAccounts(log, a.Commands.ImportCustomerAccounts)))
	}
	if a.Commands.ImportOpeningReceivables != nil {
		mux.Handle("POST /api/v1/orders/opening-receivables/bulk", customersImport(handleImportOpeningReceivables(log, a.Commands.ImportOpeningReceivables, budget)))
		mux.Handle("POST /api/v1/orders/opening-receivables/bulk/retry", customersImport(handleRetryOpeningReceivables(log, a.Commands.ImportOpeningReceivables)))
	}
}
