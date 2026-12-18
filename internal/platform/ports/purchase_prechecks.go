package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// purchasePrechecks is every courtesy refusal of a purchase, in one place: what the buyer may not do (hand the lead to a
// member), then what the company's account cannot do. All are read before a slot is taken and before any charge, so a refusal
// costs nothing. The account's own answer, in the saga, stays the decision. It writes the refusal and reports false.
func purchasePrechecks(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tenant platformlead.TenantID, lead platformlead.ID, buyer, assignee string) bool {
	if assignee != "" && assignee != buyer {
		// the lead's own 404 comes first: the assign verdict must not be a way to learn that an unlisted lead exists (ADR 0075)
		if _, err := a.Queries.GetMarketplaceLead.Handle(r.Context(), query.GetMarketplaceLeadQuery{TenantID: tenant, LeadID: lead}); err != nil {
			if errors.Is(err, platformlead.ErrNotFound) {
				httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeLeadNotFound, "")
			} else {
				log.ErrorContext(r.Context(), "purchase lead check failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			}
			return false
		}
		if !authn.Satisfies(r.Context(), permission.IdentityPermissions.Crm.Leads.Assign) {
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeAssignNotAllowed, "assigning a lead needs the assign permission")
			return false
		}
		ok, err := mayAssignTo(r.Context(), a, tenant, assignee)
		if err != nil {
			log.ErrorContext(r.Context(), "purchase assignee check failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return false
		}
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeAssigneeNotEligible, "that member cannot receive this lead")
			return false
		}
	}
	code, err := purchaseBlock(r.Context(), a, tenant)
	if err != nil {
		log.ErrorContext(r.Context(), "purchase precheck failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		return false
	}
	if code != "" {
		httpanswer.WriteProblem(w, http.StatusConflict, code, "this company cannot buy leads now")
		return false
	}
	return true
}

// mayAssignTo is the CRM's W5 rule for a bought lead's receiver (the same one POST /assign applies, ADR 0076): inside a
// restricted scope a member of the buyer's team who has not left; for the whole company any member who has not left. One
// answer for unknown, left and out of reach.
func mayAssignTo(ctx context.Context, a app.Application, tenant platformlead.TenantID, member string) (bool, error) {
	p := permission.IdentityPermissions.Crm.Leads
	scope, err := authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam, ReadUnassigned: p.ReadUnassigned})
	if err != nil {
		return false, fmt.Errorf("resolve lead scope: %w", err)
	}
	if !scope.Unrestricted() {
		return scope.MayAssignTo(member), nil
	}
	if a.Members == nil {
		return false, errors.New("no member directory wired")
	}
	current, err := a.Members.IsCurrentMember(ctx, tenancy.ID(tenant.String()), member)
	if err != nil {
		return false, fmt.Errorf("look up assignee: %w", err)
	}
	return current, nil
}
