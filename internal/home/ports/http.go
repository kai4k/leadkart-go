// Package ports is the Home summary's HTTP surface (web contract A-1).
//
//	GET /api/v1/home/summary?kind=owner|office|rep|accounts
//
// The route needs a signed-in member of a company and nothing more (a member who may
// see no widget gets a 200 with none): every widget carries the permission of its own
// app, and a widget the caller may not see is absent from the answer (never null,
// never a placeholder).
package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

const (
	errCodeInvalidKind     = "invalid_kind"
	errCodeUnauthenticated = "unauthenticated"
	errCodeInternalError   = "internal_error"
)

// TargetReachFor resolves whom the caller sets sales targets for (Orders' own rule, bound by
// the composition root so the Home counts exactly the members the targets grid offers).
type TargetReachFor func(ctx context.Context, team query.TeamReader) (leadscope.Reach, error)

// AddRoutes registers the Home summary. team reads the reporting tree for the team
// scope; approvals is the approver queue (the zero value: nobody decides); targetReach is the sales-target
// reach (nil reaches nobody); the handler is built by the composition root.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, h query.SummaryHandler, team query.TeamReader, approvals query.ApprovalQueueHandler, targetReach TargetReachFor, authority CallerAuthority, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	// The Home is every member's landing page (web review RW1-I1): the route needs a
	// signed-in member with a fresh session and nothing more, and each widget checks its
	// own permission in the handler (authn.Satisfies). A member who may see no widget
	// gets a 200 with none in it. It is the caller's OWN company's Home: an operator's
	// X-Tenant-Id scope is refused (403 tenant_scope_not_supported), as on the other
	// routes whose authority is decided inline.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	mux.Handle("GET /api/v1/home/summary", authn.RejectTenantScope(signedIn(handleSummary(log, h, team, approvals, targetReach, authority))))
}

func handleSummary(log *slog.Logger, h query.SummaryHandler, team query.TeamReader, approvals query.ApprovalQueueHandler, targetReach TargetReachFor, authority CallerAuthority) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		kind, err := query.ParseKind(r.URL.Query().Get("kind"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidKind, "kind must be owner, office, rep or accounts")
			return
		}
		period, err := query.ParsePeriod(r.URL.Query().Get("period"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, reportperiod.CodeInvalidPeriod, "period must be today, this_month, last_month, this_quarter or this_fy")
			return
		}
		p := permission.IdentityPermissions.Orders.Orders
		scope, err := authn.ResolveLeadScope(r.Context(), team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
		if err != nil {
			internal(w, log, r, "resolve scope", err)
			return
		}
		claims, _ := authn.ClaimsFromContext(r.Context())
		has := func(name string) bool { return authn.Satisfies(r.Context(), name) }
		q := query.Query{
			TenantID: tenancy.ID(tenantID), MembershipID: claims.MembershipID, Kind: kind, Has: has, Scope: scope, Tier: tier(scope, has(p.ReadTeam)), Period: period,
		}
		q.Approvals = approvals.For(callerOf(r.Context(), authority))
		q.NoLayout = claims.IsImpersonation() // a support session reads no member's layout
		crm := permission.IdentityPermissions.Crm.Leads
		q.LeadScope = func(ctx context.Context) (leadscope.Scope, error) {
			return authn.ResolveLeadScope(ctx, team, leadscope.Perms{ReadAll: crm.ReadAll, ReadTeam: crm.ReadTeam, ReadUnassigned: crm.ReadUnassigned})
		}
		q.TeamScope = func(ctx context.Context) (leadscope.Scope, error) {
			ids := permission.IdentityPermissions
			return authn.ResolveLeadScope(ctx, team, leadscope.Perms{ReadAll: ids.Meta.TenantAdmin, ReadTeam: ids.Reports.Performance.ViewTeam})
		}
		if targetReach != nil {
			q.TargetReach = func(ctx context.Context) (leadscope.Reach, error) { return targetReach(ctx, team) }
		}
		s, err := h.Handle(r.Context(), q)
		if err != nil {
			internal(w, log, r, "summary", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, toDTO(s))
	})
}

// tier names the widest scope the caller's orders permissions give them.
func tier(scope leadscope.Scope, readsTeam bool) string {
	switch {
	case scope.Unrestricted():
		return "all"
	case readsTeam:
		return "team"
	default:
		return "own"
	}
}

func internal(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	log.ErrorContext(r.Context(), "home: "+op, "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
}
