package ports

import (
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok || effTenant == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		actor, ok := importActor(r, tid)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		req, ok := bulkimport.DecodeLanding[command.ImportCustomerRow](w, r, ids.NewV7)
		if !ok {
			return
		}
		res, err := a.Commands.ImportCustomerAccounts.Handle(r.Context(), command.ImportCustomerAccountsCommand{
			TenantID: tid, Actor: actor, Request: req, CommandID: bulkimport.CommandIDOf(r),
		})
		if err != nil {
			if bulkimport.WriteError(w, err) {
				return
			}
			log.ErrorContext(r.Context(), "import customer accounts failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		bulkimport.WriteLanded(w, res)
	})
}

// importActor is who lands the rows: the caller's own membership when it acts as a member of tid,
// else the operator person behind an impersonation session (LeadKart staff hold no membership in the
// company). false when it is neither.
func importActor(r *http.Request, tid tenant.ID) (bulkimport.Actor, bool) {
	a := authn.AuthorityFrom(r.Context())
	if a.ActsAsMemberOf(tid) {
		id, err := uuid.Parse(a.MembershipID().String())
		return bulkimport.Actor{MembershipID: id}, err == nil
	}
	if !a.IsImpersonation() {
		return bulkimport.Actor{}, false
	}
	id, err := uuid.Parse(string(a.OperatorPersonID()))
	return bulkimport.Actor{OperatorPersonID: id}, err == nil
}
