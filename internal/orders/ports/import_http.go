package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// handleImportCustomerAccounts is POST /api/v1/orders/customer-accounts/bulk: one chunk (at most
// bulkimport.MaxRows rows) of the workbook's Customers sheet, landed row by row (ADR 0081). A dry run
// (import_id optional: Go mints it) answers every row's state and writes nothing; a commit (X-Command-Id
// required) writes the created and incomplete customers (CRM leads, converted, source imported, and an
// account when the row sets credit terms or a limit) and holds the to-fix rows in the Import inbox.
// Both answer 200 {import_id, results}. The author is the importing member, or the operator of an
// impersonation session (ADR 0076).
func handleImportCustomerAccounts(log *slog.Logger, a app.Application) http.Handler {
	return handleLanding(log, "import customer accounts", func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor,
		req bulkimport.LandingRequest[command.ImportCustomerRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
		return a.Commands.ImportCustomerAccounts.Handle(ctx, command.ImportCustomerAccountsCommand{
			TenantID: tid, Actor: actor, Request: req, CommandID: commandID,
		})
	})
}

// handleImportOpeningBills is POST /api/v1/orders/opening-bills/bulk: one chunk of the workbook's Open
// bills sheet, landed row by row (ADR 0081), answered as the customers' chunk is. A commit posts each
// customer's open bill or opening difference as an opening receivable and each supplier's as a
// Purchase opening payable, once per source key, and holds the to-fix rows in the Import inbox.
func handleImportOpeningBills(log *slog.Logger, a app.Application) http.Handler {
	return handleLanding(log, "import opening bills", func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor,
		req bulkimport.LandingRequest[command.ImportOpeningBillRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
		return a.Commands.ImportOpeningBills.Handle(ctx, command.ImportOpeningBillsCommand{
			TenantID: tid, Actor: actor, Request: req, CommandID: commandID,
		})
	})
}

// handleLanding is one Orders workbook kind's bulk route: the caller's company and import actor, the
// chunk decoded strictly (R the kind's row), then land's answer (200 {import_id, results}) or its
// error (bulkimport.WriteError's 400 / 409 / 429, else a logged 500).
func handleLanding[R any](log *slog.Logger, what string, // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	land func(context.Context, tenant.ID, bulkimport.Actor, bulkimport.LandingRequest[R], uuid.UUID) (bulkimport.LandingResult, error),
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok || effTenant == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		actor, ok := authn.ImportActor(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		req, ok := bulkimport.DecodeLanding[R](w, r, ids.NewV7)
		if !ok {
			return
		}
		res, err := land(r.Context(), tenant.ID(effTenant), actor, req, bulkimport.CommandIDOf(r))
		if err != nil {
			if bulkimport.WriteError(w, err) {
				return
			}
			log.ErrorContext(r.Context(), what+" failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		bulkimport.WriteLanded(w, res)
	})
}
