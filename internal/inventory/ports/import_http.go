package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// handleImportProducts is POST /api/v1/inventory/products/bulk: one chunk (at most
// bulkimport.MaxRows rows) of a products import into the caller's company (or the operator's scope
// company), landed row by row (ADR 0081). 200 answers every row's state (created, incomplete,
// already_there, to_fix) with its record id on a commit. A commit must carry X-Command-Id (400
// import_command_id_required); 409 import_conflict when the company changed under it; 429 when the
// company's import budget is spent.
func handleImportProducts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := importCaller(w, r)
		if !ok {
			return
		}
		req, ok := bulkimport.DecodeLanding[command.ImportProductRow](w, r, uuid.New)
		if !ok {
			return
		}
		res, err := a.Commands.ImportProducts.Handle(r.Context(), command.ImportProductsCommand{
			TenantID: tid, Actor: actor, Request: req, CommandID: bulkimport.CommandIDOf(r),
		})
		if err != nil {
			writeImportError(w, log, r, "import products", err)
			return
		}
		bulkimport.WriteLanded(w, res)
	})
}

// handleImportBatches is POST /api/v1/inventory/batches/bulk: one chunk of a batches import, as
// [handleImportProducts]; a batch's opening stock is posted with it.
func handleImportBatches(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := importCaller(w, r)
		if !ok {
			return
		}
		req, ok := bulkimport.DecodeLanding[command.ImportBatchRow](w, r, uuid.New)
		if !ok {
			return
		}
		res, err := a.Commands.ImportBatches.Handle(r.Context(), command.ImportBatchesCommand{
			TenantID: tid, Actor: actor, Request: req, CommandID: bulkimport.CommandIDOf(r),
		})
		if err != nil {
			writeImportError(w, log, r, "import batches", err)
			return
		}
		bulkimport.WriteLanded(w, res)
	})
}

// importCaller is the company a chunk lands in and its author (preflight H1): the caller's
// membership when they are a member of the company acting as themselves, else LeadKart staff's
// person (an impersonation session or the operator scope). It writes 401 and answers false when the
// request carries no company or no author.
func importCaller(w http.ResponseWriter, r *http.Request) (tenant.ID, bulkimport.Actor, bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return "", bulkimport.Actor{}, false
	}
	actor, ok := importActor(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return "", bulkimport.Actor{}, false
	}
	return tenant.ID(effTenant), actor, true
}

// importActor is the author of an import request: exactly one of the membership and the operator
// person; false when neither reads as a UUID.
func importActor(ctx context.Context) (bulkimport.Actor, bool) {
	if m := authn.ActorMembershipID(ctx); m != "" {
		id, err := uuid.Parse(m)
		return bulkimport.Actor{MembershipID: id}, err == nil
	}
	id, err := uuid.Parse(authn.AuthorityFrom(ctx).OperatorPersonID().String())
	return bulkimport.Actor{OperatorPersonID: id}, err == nil && id != uuid.Nil
}

// writeImportError answers the bulk refusals (429, 409, 413, and 400 for a commit without a command
// id), else 500.
func writeImportError(w http.ResponseWriter, log *slog.Logger, r *http.Request, what string, err error) {
	if bulkimport.WriteError(w, err) {
		return
	}
	log.ErrorContext(r.Context(), what+" failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}
