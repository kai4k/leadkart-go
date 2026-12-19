package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// handleCorrectBatch is POST /inventory/batches/{batchId}/corrections: changes printed details typed
// wrong while the batch has not been reserved, sold or returned to its maker.
func handleCorrectBatch(log *slog.Logger, a app.Application) http.Handler {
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
		var req CorrectBatchRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		correction := batch.Correction{
			BatchNumber: req.BatchNumber, ManufactureDate: req.ManufactureDate, MRPPaise: req.MRPPaise,
			ManufacturerName: req.ManufacturerName, ManufacturingLicenceNumber: req.ManufacturingLicenceNumber,
		}
		if req.Expiry != nil {
			exp, err := expiry.ParsePrintedMonth(*req.Expiry)
			if err != nil {
				httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
					map[string][]string{"expiry": {ruleInvalidFormat}})
				return
			}
			correction.ExpiryDate = &exp
		}
		tid, bid := tenant.ID(effTenant), batch.ID(id.String())
		err := a.Commands.CorrectBatch.Handle(r.Context(), command.CorrectBatchCommand{
			TenantID: tid, ActorMembershipID: membership.ID(c.MembershipID), BatchID: bid,
			Correction: correction, Reason: req.Reason,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[BatchDto]{
			Log: log, What: "read batch after correction", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { writeCorrectBatchError(r.Context(), w, log, err) },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Read)
			},
			Read: func(ctx context.Context) (BatchDto, error) {
				v, err := a.Queries.GetBatch.Handle(ctx, query.GetBatchQuery{TenantID: tid, BatchID: bid})
				if err != nil {
					return BatchDto{}, err
				}
				return batchViewToDto(v), nil
			},
			Hidden:    func(err error) bool { return errors.Is(err, batch.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func writeCorrectBatchError(ctx context.Context, w http.ResponseWriter, log *slog.Logger, err error) {
	switch {
	case completenesshttp.WriteNotSet(w, err, batchFillMembers):
	case errors.Is(err, batch.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "")
	case errors.Is(err, batch.ErrCommitted):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchCommitted, "")
	case errors.Is(err, batch.ErrNothingToCorrect):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeNothingToCorrect, "")
	case errors.Is(err, batch.ErrBatchNumberTaken):
		httpanswer.WriteFieldProblem(w, http.StatusConflict, ErrCodeBatchNumberTaken, "batch_number already exists for this product",
			map[string][]string{"batch_number": {ErrCodeBatchNumberTaken}})
	case errors.Is(err, batch.ErrManufactureDateInFuture):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
			map[string][]string{"manufacture_date": {ruleInFuture}})
	case errors.Is(err, batch.ErrConcurrencyConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeConcurrencyConflict, "batch was modified concurrently; retry")
	case errors.Is(err, batch.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(ctx, "correct batch failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// handleCorrectProduct is POST /inventory/products/{productId}/corrections: changes an HSN code, pack
// size or dosage form typed wrong, with a reason.
func handleCorrectProduct(log *slog.Logger, a app.Application) http.Handler {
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
		id, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		var req CorrectProductRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		tid, pid := tenant.ID(effTenant), product.ID(id.String())
		err := a.Commands.CorrectProduct.Handle(r.Context(), command.CorrectProductCommand{
			TenantID: tid, ProductID: pid, ActorMembershipID: membership.ID(c.MembershipID),
			Correction: product.Correction{HSNCode: req.HSNCode, PackSize: req.PackSize, DosageForm: req.DosageForm},
			Reason:     req.Reason,
		})
		writeProductResult(w, log, r, a, tid, pid, "correct product", err)
	})
}
