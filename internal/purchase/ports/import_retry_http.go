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
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// A kind's POST …/bulk/retry (design 2026-12-12 §4.2.3) is the shared bulkimporthttp.RetryHandler over the
// kind's own command: it reads the held row and lands its payload under the row's import (in a transaction of
// its own), so the retry spends none of the company's budget.

// retryRoute is the kind's retry handler for the route.
func retryRoute(log *slog.Logger, what string, retry bulkimporthttp.RetryFunc) http.Handler {
	return bulkimporthttp.RetryHandler(log, what, authn.ImportCaller, authn.ImportableKinds, retry)
}

// retrySuppliers is the suppliers kind's retry: its command with the held row named.
func retrySuppliers(h *command.ImportSuppliersHandler) bulkimporthttp.RetryFunc {
	return func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
		return h.Handle(ctx, command.ImportSuppliersCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
	}
}

// retryOpeningPayables is the opening_payables kind's retry.
func retryOpeningPayables(h *command.ImportOpeningPayableRowsHandler) bulkimporthttp.RetryFunc {
	return func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
		return h.Handle(ctx, command.ImportOpeningPayableRowsCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
	}
}

// What a failed retry logs.
const (
	retrySuppliersWhat       = "purchase: retry suppliers import row"
	retryOpeningPayablesWhat = "purchase: retry opening payables import row"
)
