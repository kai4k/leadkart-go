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
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// handleRetryCustomerAccounts is POST /api/v1/orders/customer-accounts/bulk/retry (design 2026-12-12
// §4.2.3): the shared retry route over the kind's own import command.
func handleRetryCustomerAccounts(log *slog.Logger, h *command.ImportCustomerAccountsHandler) http.Handler {
	return bulkimporthttp.RetryHandler(log, "retry customer accounts", authn.ImportCaller, authn.ImportableKinds,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportCustomerAccountsCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
		})
}

// handleRetryOpeningReceivables is POST /api/v1/orders/opening-receivables/bulk/retry.
func handleRetryOpeningReceivables(log *slog.Logger, h *command.ImportOpeningReceivablesHandler) http.Handler {
	return bulkimporthttp.RetryHandler(log, "retry opening receivables", authn.ImportCaller, authn.ImportableKinds,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportOpeningReceivablesCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
		})
}
