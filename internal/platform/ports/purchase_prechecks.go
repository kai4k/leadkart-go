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
//
// The assign verdict comes first and the lead's visibility only when the verdict refuses, to choose the lead's 404 over a 403 or 422
// (the verdict must not be a way to learn that an unlisted lead exists, ADR 0075): one light existence probe, never the detail read.
// A purchase that passes the verdict leaves the lead's own answer (404, sold out) to the purchase. A checkout passes no lead: its verdict
// refuses the whole cart alike, so there is nothing to probe.
func purchasePrechecks(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tenant platformlead.TenantID, lead platformlead.ID, buyer, assignee string) bool {
	if assignee != "" && assignee != buyer {
		status, code, detail, err := assignVerdict(r.Context(), a, tenant, assignee)
		if err != nil {
			log.ErrorContext(r.Context(), "purchase assignee check failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return false
		}
		if status != 0 {
			if lead == "" { // a checkout: the verdict is the same for every lead of the cart, so it tells nothing of any one
				httpanswer.WriteProblem(w, status, code, detail)
				return false
			}
			visible, err := a.Queries.LeadVisible.Handle(r.Context(), query.LeadVisibleQuery{TenantID: tenant, LeadID: lead})
			switch {
			case err != nil:
				log.ErrorContext(r.Context(), "purchase lead check failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			case !visible:
				httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeLeadNotFound, "")
			default:
				httpanswer.WriteProblem(w, status, code, detail)
			}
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

// assignVerdict is whether the buyer may hand the lead to the assignee: status 0 when so, else the refusal's status, code and detail.
func assignVerdict(ctx context.Context, a app.Application, tenant platformlead.TenantID, assignee string) (status int, code, detail string, err error) {
	if !authn.Satisfies(ctx, permission.IdentityPermissions.Crm.Leads.Assign) {
		return http.StatusForbidden, ErrCodeAssignNotAllowed, "assigning a lead needs the assign permission", nil
	}
	ok, err := mayAssignTo(ctx, a, tenant, assignee)
	if err != nil {
		return 0, "", "", err
	}
	if !ok {
		return http.StatusUnprocessableEntity, ErrCodeAssigneeNotEligible, "that member cannot receive this lead", nil
	}
	return 0, "", "", nil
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
