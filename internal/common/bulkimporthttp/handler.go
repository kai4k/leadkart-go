package bulkimporthttp

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The answers [Handler] gives of its own (every module's codes for them).
const (
	errCodeUnauthenticated = "unauthenticated"
	errCodeInternal        = "internal_error"
)

// Caller is the company a chunk lands in and its author, from the request's verified session; false
// when the request carries either not (authn.ImportCaller).
type Caller func(ctx context.Context) (tenancy.ID, bulkimport.Actor, bool)

// LandFunc lands one decoded chunk of a per-row kind for tid, authored by actor, under the request's
// X-Command-Id (uuid.Nil without one): the kind's import command.
type LandFunc[R any] func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[R], commandID uuid.UUID) (bulkimport.LandingResult, error) // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.

// Handler is every per-row kind's bulk route (ADR 0081; suppliers, products, batches, customer
// accounts, opening bills): the caller's company and author (401 unauthenticated without), the chunk
// read by [DecodeLanding] (a dry run without import_id lands under a minted one), then land's answer,
// 200 {import_id, results} ([WriteLanded]), or its error: the bulk refusals of [WriteError], else a
// 500 internal_error, logged as what failed, naming nothing of the error.
func Handler[R any](log *slog.Logger, what string, caller Caller, land LandFunc[R]) http.Handler { // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := caller(r.Context())
		if !ok || tid.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		req, ok := DecodeLanding[R](w, r, ids.NewV7)
		if !ok {
			return
		}
		res, err := land(r.Context(), tid, actor, req, CommandIDOf(r))
		if err != nil {
			if WriteError(w, err) {
				return
			}
			log.ErrorContext(r.Context(), what+" failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternal, "")
			return
		}
		WriteLanded(w, res)
	})
}
