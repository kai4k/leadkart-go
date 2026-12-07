package ports

import (
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// handleImportUsers is POST /api/v1/users/bulk: one chunk (at most bulkimport.MaxRows rows) of a
// team import into the caller's company (or the operator's scope company). The body is the shared
// bulk-import request; a dry run answers 200 with every row's verdict and writes nothing, a commit
// answers 200 with the verdicts (and the new membership ids) or 422 import_chunk_refused with the
// verdicts and nothing written. A commit must carry X-Command-Id (400 import_command_id_required:
// the command refuses it before anything is read). The new members' creator is derived from the
// actor by the command.
func handleImportUsers(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		req, ok := bulkimport.Decode[command.ImportMemberRow](w, r)
		if !ok {
			return
		}
		res, err := a.Commands.ImportMembers.Handle(r.Context(), command.ImportMembersCommand{
			TenantID:  tenant.ID(tid),
			Actor:     authn.AuthorityFrom(r.Context()),
			Request:   req,
			CommandID: commandIDOf(r),
		})
		if err != nil {
			writeImportError(w, log, r, err)
			return
		}
		bulkimport.WriteResults(w, res.Results)
	})
}

// commandIDOf is the request's X-Command-Id, or zero when it names none (refused on a commit by
// the command). The idempotency middleware has already refused a malformed one (400), so a value
// that does not parse is simply absent here.
func commandIDOf(r *http.Request) uuid.UUID {
	id, err := uuid.Parse(r.Header.Get(idempotency.CommandIDHeader))
	if err != nil {
		return uuid.Nil
	}
	return id
}

// writeImportError answers the bulk refusals (422, 429, 409, 413, and 400 for a commit without a
// command id) and otherwise the authority and text refusals every member write shares, else 500.
func writeImportError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	if bulkimport.WriteError(w, err) || writeAuthorityError(w, err) {
		return
	}
	log.ErrorContext(r.Context(), "import users failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}
