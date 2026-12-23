package ports

import (
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// AddBulkRoutes registers the bulk import routes this module serves ([BulkRoutes]) over the company's
// bulk budget, which each route spends once per dry run or commit after the chunk's start is checked
// (bulkimporthttp.Admit; a refused chunk spends nothing). Plan 2026-12-07: a team import chunk (dry run
// or all-or-nothing commit) is admin tier only; the 1 MiB body bound is the decode's; X-Command-Id
// replays a lost answer (the idempotency middleware).
func AddBulkRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if budget == nil {
		panic("identity ports: AddBulkRoutes budget required")
	}
	usersImport := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Users.Import)
	mux.Handle("POST /api/v1/users/bulk", authn.TenantScopeWritable(usersImport(handleImportUsers(log, a, budget))))
}

// handleImportUsers is POST /api/v1/users/bulk: one chunk (at most bulkimport.MaxRows rows) of a
// team import into the caller's company (or the operator's scope company). The body is the shared
// bulk-import request; a dry run answers 200 with every row's verdict and writes nothing, a commit
// answers 200 with the verdicts (and the new membership ids) or 422 import_chunk_refused with the
// verdicts and nothing written. A commit must carry X-Command-Id (400 command_id_required:
// the command refuses it before anything is read). The new members' creator is derived from the
// actor by the command.
func handleImportUsers(log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := authn.ImportCaller(r.Context())
		if !ok || tid.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		req, ok := bulkimporthttp.Decode[command.ImportMemberRow](w, r)
		if !ok {
			return
		}
		commandID := bulkimporthttp.CommandIDOf(r)
		err := bulkimporthttp.Admit(budget, tid, bulkimport.Start{Actor: actor, DryRun: req.DryRun, CommandID: commandID})
		var res command.ImportMembersResult
		if err == nil {
			res, err = a.Commands.ImportMembers.Handle(r.Context(), command.ImportMembersCommand{
				TenantID:  tenancy.ID(tid),
				Actor:     identityquery.AuthorityFrom(r.Context()),
				Request:   req,
				CommandID: commandID,
			})
		}
		if err != nil {
			writeImportError(w, log, r, err)
			return
		}
		bulkimporthttp.WriteResults(w, res.Results)
	})
}

// writeImportError answers the bulk refusals (422, 429, 409, 413, and 400 for a commit without a
// command id) and otherwise the authority and text refusals every member write shares, else 500.
func writeImportError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	if bulkimporthttp.WriteError(w, err) || writeAuthorityError(w, err) {
		return
	}
	log.ErrorContext(r.Context(), "import users failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}

// BulkRoutes are the bulk import routes this module serves (design 2026-12-12 §4.9): cmd/api composes
// every module's into the idempotency middleware's oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{{Kind: bulkimport.KindUsers, Path: "/api/v1/users/bulk"}}
}
