package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

func handleReverseStockMovement(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "movementId")
		if !ok {
			return
		}
		var req ReverseRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		out, err := a.Commands.ReverseStockMovement.Handle(r.Context(), command.ReverseStockMovementCommand{
			TenantID: tenancy.ID(effTenant), ActorID: memberid.ID(c.MembershipID),
			MovementID: stockmovement.ID(id.String()), Reason: req.Reason,
		})
		if errors.Is(err, stockmovement.ErrNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "movement not found")
			return
		}
		if err != nil {
			writeStockChangeError(w, r, log, "reverse stock movement failed", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, ReverseMovementResponse{RequestID: out.RequestID.String(), MovementID: out.MovementID.String()})
	})
}

func handleReverseStockCount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "countId")
		if !ok {
			return
		}
		var req ReverseRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		result, err := a.Commands.ReverseStockCount.Handle(r.Context(), command.ReverseStockCountCommand{
			TenantID: tenancy.ID(effTenant), ActorID: memberid.ID(c.MembershipID),
			ID: stockcount.ID(id.String()), Reason: req.Reason,
		})
		if errors.Is(err, stockcount.ErrNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "stock count not found")
			return
		}
		if err != nil {
			writeStockChangeError(w, r, log, "reverse stock count failed", err)
			return
		}
		out := ReverseStockCountResponse{RequestIDs: make([]string, len(result.RequestIDs))}
		for i, requestID := range result.RequestIDs {
			out.RequestIDs[i] = requestID.String()
		}
		httpanswer.WriteJSON(w, http.StatusCreated, out)
	})
}
