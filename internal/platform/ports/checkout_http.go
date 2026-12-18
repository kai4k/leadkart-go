package ports

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// CheckoutBody is a cart: one to fifty distinct leads, and the colleague who receives each bought lead in the CRM (as the purchase's).
type CheckoutBody struct {
	LeadIDs              []string `json:"lead_ids"`
	AssignToMembershipID string   `json:"assign_to_membership_id,omitzero"`
}

// CheckoutLineDto is what became of one lead of the cart.
type CheckoutLineDto struct {
	LeadID     string `json:"lead_id"`
	Result     string `json:"result"`
	PurchaseID string `json:"purchase_id,omitzero"`
}

// CheckoutResponse has a line for every lead, in the order the cart gave them.
type CheckoutResponse struct {
	Lines []CheckoutLineDto `json:"lines"`
}

// handleCheckout buys a cart (design call 2.13). The courtesy prechecks run once for the cart (the account's block, the assign
// verdict), then every lead is its own purchase request: the answer is 200 with a line for each, a refusal of one never stopping the
// others. It is not a resource write (ADR 0074 section 4: the checkout's envelope is the lines); a replay answers the first answer.
func handleCheckout(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req CheckoutBody
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		membershipID, mok := membershipIDFromCtx(r)
		if !ok || !mok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		leads := make([]platformlead.ID, 0, len(req.LeadIDs))
		for _, raw := range req.LeadIDs {
			id, ok := authn.CanonicalID(raw)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidLeadID, "every lead_id must be a UUID")
				return
			}
			leads = append(leads, platformlead.ID(id))
		}
		assignee := ""
		if req.AssignToMembershipID != "" {
			if assignee, ok = authn.CanonicalID(req.AssignToMembershipID); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "assign_to_membership_id must be a UUID")
				return
			}
		}
		tenant := platformlead.TenantID(c.TenantID)
		if err := command.CheckCart(leads); err != nil {
			// before the account is asked: a cart that is no cart costs nothing
			httpanswer.WriteInputRefusal(w, err)
			return
		}
		if !purchasePrechecks(w, r, log, a, tenant, "", membershipID, assignee) {
			return
		}
		out, err := a.Commands.Checkout.Handle(r.Context(), command.CheckoutCommand{
			TenantID: tenant, MembershipID: unverifiedcontact.MembershipID(membershipID), LeadIDs: leads,
			AssignToMembershipID: unverifiedcontact.MembershipID(assignee),
		})
		if err != nil {
			if !httpanswer.WriteInputRefusal(w, err) {
				log.ErrorContext(r.Context(), "checkout failed", "err", err, "lines_done", len(out.Lines))
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			}
			return
		}
		resp := CheckoutResponse{Lines: make([]CheckoutLineDto, 0, len(out.Lines))}
		for _, l := range out.Lines {
			resp.Lines = append(resp.Lines, CheckoutLineDto{LeadID: l.LeadID.String(), Result: l.Result, PurchaseID: l.PurchaseID.String()})
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}
