package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// handleBlockBatch is POST /inventory/batches/{batchId}/block and /unblock; change is the command.
func handleBlockBatch(log *slog.Logger, a app.Application, change command.BlockBatchHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "batchId")
		if !ok {
			return
		}
		var req BlockBatchRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		tid, bid := tenancy.ID(effTenant), batch.ID(id.String())
		err := change.Handle(r.Context(), command.BlockBatchCommand{
			TenantID: tid, ActorMembershipID: memberid.ID(c.MembershipID), BatchID: bid, Reason: req.Reason,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[BatchDto]{
			Log: log, What: "read batch after block change", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { writeBlockBatchError(r.Context(), w, log, err) },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Read)
			},
			Read: func(ctx context.Context) (BatchDto, error) {
				v, err := a.Queries.GetBatch.Handle(ctx, query.GetBatchQuery{TenantID: tid, BatchID: bid})
				if err != nil {
					return BatchDto{}, err
				}
				return batchViewToDto(ctx, v), nil
			},
			Hidden:    func(err error) bool { return errors.Is(err, batch.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func writeBlockBatchError(ctx context.Context, w http.ResponseWriter, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, batch.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "")
	case errors.Is(err, batch.ErrBlocked):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchBlocked, "")
	case errors.Is(err, batch.ErrNotBlocked):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchNotBlocked, "")
	case errors.Is(err, batch.ErrConcurrencyConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeConcurrencyConflict, "batch was modified concurrently; retry")
	case errors.Is(err, batch.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(ctx, "block batch failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
