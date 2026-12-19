package ports

import (
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// parseBulkProductIDs reads a bulk call's medicines, each once, or writes the 400 that names what is wrong.
func parseBulkProductIDs(w http.ResponseWriter, log *slog.Logger, r *http.Request) ([]product.ID, bool) {
	var req BulkProductsRequest
	if !decodeStrict(w, r, &req) {
		return nil, false
	}
	if len(req.ProductIDs) == 0 {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidSelection, "name at least one medicine")
		return nil, false
	}
	seen := make(map[string]struct{}, len(req.ProductIDs))
	ids := make([]product.ID, 0, len(req.ProductIDs))
	for _, raw := range req.ProductIDs {
		id, ok := authn.CanonicalID(raw)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "product_ids must be UUIDs")
			return nil, false
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			ids = append(ids, product.ID(id))
		}
	}
	if len(ids) > command.MaxBulkProducts {
		log.InfoContext(r.Context(), "bulk products refused: too many", "count", len(ids))
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeTooManyProducts, "at most 200 medicines per call")
		return nil, false
	}
	return ids, true
}

// handleBulkProductState is POST /api/v1/inventory/products/deactivations and reactivations.
func handleBulkProductState(log *slog.Logger, a app.Application, active bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		ids, ok := parseBulkProductIDs(w, log, r)
		if !ok {
			return
		}
		out, err := a.Commands.BulkProductState.Handle(r.Context(), command.BulkProductStateCommand{
			TenantID:          tenant.ID(effTenant),
			ProductIDs:        ids,
			Active:            active,
			ActorMembershipID: membership.ID(c.MembershipID),
		})
		if err != nil {
			log.ErrorContext(r.Context(), "bulk product state failed", "err", err, "changed", out.Changed)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		resp := BulkProductsResponse{Changed: out.Changed, Skipped: make([]BulkProductSkippedDto, 0, len(out.Skipped))}
		for _, s := range out.Skipped {
			if s.Err != nil {
				log.ErrorContext(r.Context(), "bulk product state: one medicine failed", "product_id", s.ID, "err", s.Err)
			}
			resp.Skipped = append(resp.Skipped, BulkProductSkippedDto{ProductID: s.ID.String(), Code: s.Code})
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}
