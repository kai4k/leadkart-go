package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// Error codes of the sales-targets routes. Wire-stable.
const (
	errCodeInvalidPeriod     = "invalid_period"
	errCodeInvalidMemberID   = "invalid_membership_id"
	errCodeTargetNotFound    = "target_not_found"
	errCodeVersionConflict   = "target_version_conflict"
	errCodeMemberNotEligible = "member_not_eligible"
	errCodePeriodLocked      = "period_locked"
	errCodeProductInactive   = "product_inactive"
	errCodeSelfModification  = "self_modification_forbidden"
	errCodeTooManyPlans      = "too_many_plans"
	errCodeInvalidTargetPlan = "invalid_target_plan"
)

// AddTargetRoutes registers the sales-target routes (api/v1/sales-targets):
//
//	GET /api/v1/sales-targets?from=&to=[&member=me]        the board (orders.orders.read, under the orders scope)
//	PUT /api/v1/sales-targets/{periodId}                     the grid save (orders.targets.manage)
//	GET /api/v1/sales-targets/{membershipId}/{periodId}/history   the trail (orders.orders.read, under the scope)
func AddTargetRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions.Orders
	read := authn.RequirePermission(verifier, stampValidator, p.Orders.Read)
	manage := authn.RequirePermission(verifier, stampValidator, p.Targets.Manage)
	mux.Handle("GET /api/v1/sales-targets", read(handleGetTargets(log, a)))
	mux.Handle("PUT /api/v1/sales-targets/{periodId}", manage(handleSetTargets(log, a)))
	mux.Handle("GET /api/v1/sales-targets/{membershipId}/{periodId}/history", read(handleTargetHistory(log, a)))
}

// targetsAnyone is the Owner and Admin tier (tenant.admin) and platform staff acting in the
// company: they may set any member, and edit a past month with a reason.
func targetsAnyone(r *http.Request) bool {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		return false
	}
	return authn.CanActAcrossTenants(c) || authn.Satisfies(r.Context(), permission.IdentityPermissions.Meta.TenantAdmin)
}

func targetNodeDto(n query.TargetNodeView) SalesTargetNodeDto {
	d := SalesTargetNodeDto{
		MembershipID: n.MembershipID, PersonID: n.PersonID, Name: n.Name, Active: n.Active, ReportsTo: n.ReportsTo, Depth: n.Depth,
		TargetPaise: n.TargetPaise, AchievedPaise: n.AchievedPaise, TeamTargetPaise: n.TeamTargetPaise,
		TeamAchievedPaise: n.TeamAchievedPaise, Version: n.Version, Products: make([]SalesTargetProductDto, 0, len(n.Products)),
	}
	for _, pr := range n.Products {
		d.Products = append(d.Products, SalesTargetProductDto{ProductID: pr.ProductID, Name: pr.Name, TargetQty: pr.TargetQty, SoldQty: pr.SoldQty})
	}
	return d
}

func targetsDto(v query.TargetsView) SalesTargetsResponse {
	out := SalesTargetsResponse{Basis: v.Basis, From: v.From, To: v.To, AsOf: v.AsOf.Format(time.RFC3339), Nodes: make([]SalesTargetNodeDto, 0, len(v.Nodes))}
	for _, n := range v.Nodes {
		out.Nodes = append(out.Nodes, targetNodeDto(n))
	}
	return out
}

// readTargets is the one read behind the GET and the grid save's answer: the caller's orders
// scope decides the members.
func readTargets(r *http.Request, a app.Application, tid tenant.ID, from, to string, onlyMe bool) (query.TargetsView, error) {
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		return query.TargetsView{}, err
	}
	caller := ""
	if c, ok := authn.ClaimsFromContext(r.Context()); ok {
		caller = c.MembershipID
	}
	return a.Queries.GetTargets.Handle(r.Context(), query.GetTargetsQuery{
		TenantID: tid, CallerID: caller, Scope: scope, From: from, To: to, OnlyCaller: onlyMe,
	})
}

func handleGetTargets(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		from, to := q.Get("from"), q.Get("to")
		if from == "" || to == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "from and to are months, YYYY-MM")
			return
		}
		view, err := readTargets(r, a, tid, from, to, q.Get("member") == "me")
		if errors.Is(err, query.ErrInvalidPeriod) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "from and to are months, YYYY-MM, at most twelve apart")
			return
		}
		if err != nil {
			internal(w, log, r, "get targets", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, targetsDto(view))
	})
}

func handleTargetHistory(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		member, ok := authn.CanonicalID(r.PathValue("membershipId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMemberID, "membershipId must be a UUID")
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "target history: scope", err)
			return
		}
		v, err := a.Queries.GetTargetHistory.Handle(r.Context(), query.GetTargetHistoryQuery{
			TenantID: tid, Scope: scope, Member: member, Period: r.PathValue("periodId"),
		})
		switch {
		case errors.Is(err, query.ErrInvalidPeriod):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM")
			return
		case errors.Is(err, query.ErrTargetHistoryNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeTargetNotFound, "")
			return
		case err != nil:
			internal(w, log, r, "target history", err)
			return
		}
		out := SalesTargetHistoryResponse{MembershipID: v.MembershipID, Period: v.Period, Versions: make([]SalesTargetVersionDto, 0, len(v.Rows))}
		for _, row := range v.Rows {
			d := SalesTargetVersionDto{
				Version: row.Version, ValuePaise: row.ValuePaise, ChangedBy: row.ChangedBy, ChangedByName: row.ChangedByName,
				Reason: row.Reason, ChangedAt: row.ChangedAt.Format(time.RFC3339), Products: make([]SalesTargetProductDto, 0, len(row.Lines)),
			}
			for _, l := range row.Lines {
				d.Products = append(d.Products, SalesTargetProductDto{ProductID: l.ProductID, Name: l.Name, TargetQty: l.TargetQty})
			}
			out.Versions = append(out.Versions, d)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleSetTargets(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		period, err := targetplan.ParsePeriod(r.PathValue("periodId"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM")
			return
		}
		var req SetSalesTargetsRequest
		if !decode(w, r, &req) {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "set targets: scope", err)
			return
		}
		cmd := command.SetTargetsCommand{
			TenantID: tid, Period: period.String(), Reason: req.Reason,
			Anyone:  targetsAnyone(r),
			InScope: scope.Allows,
		}
		// An impersonation token's membership is the session's, not a member of the company:
		// the operator is named by the act claim and the plan keeps no member as its author.
		if m := authn.ActorMembershipID(r.Context()); m != "" {
			cmd.Actor = membership.ID(m)
		} else if c, ok := authn.ClaimsFromContext(r.Context()); ok && c.Act != nil {
			cmd.ActSub = c.Act.Sub
		}
		for _, pl := range req.Plans {
			id, ok := authn.CanonicalID(pl.MembershipID)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMemberID, "membership_id must be a UUID")
				return
			}
			in := command.TargetPlanInput{MembershipID: id, ValuePaise: pl.ValuePaise, ExpectedVersion: pl.ExpectedVersion}
			if pl.Lines != nil {
				lines := make([]command.TargetLineInput, 0, len(*pl.Lines))
				for _, l := range *pl.Lines {
					pid, ok := authn.CanonicalID(l.ProductID)
					if !ok {
						httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "product_id must be a UUID")
						return
					}
					lines = append(lines, command.TargetLineInput{ProductID: pid, Quantity: l.Quantity})
				}
				in.Lines = &lines
			}
			cmd.Plans = append(cmd.Plans, in)
		}
		if err := a.Commands.SetTargets.Handle(r.Context(), cmd); err != nil {
			writeTargetsError(w, log, r, err)
			return
		}
		// The answer is the board of that month, as the GET returns it to this caller (ADR 0074);
		// 204 when the caller may write but not read it.
		view, err := readTargets(r, a, tid, period.String(), period.String(), false)
		if err != nil {
			log.WarnContext(r.Context(), "set targets: answer read failed after the write", "err", err)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, targetsDto(view))
	})
}

func writeTargetsError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	var (
		vc *command.VersionConflictError
		ne *command.NotEligibleError
	)
	switch {
	case errors.As(err, &vc):
		httpanswer.WriteJSON(w, http.StatusConflict, TargetConflictResponse{
			Type: httpanswer.ProblemType(errCodeVersionConflict), Title: http.StatusText(http.StatusConflict), Status: http.StatusConflict,
			Detail: "the target changed since it was loaded; reload and apply the change again", Error: errCodeVersionConflict,
			Message: "the target changed since it was loaded; reload and apply the change again", MembershipID: vc.MembershipID, CurrentVersion: vc.CurrentVersion,
		})
	case errors.As(err, &ne):
		httpanswer.WriteJSON(w, http.StatusUnprocessableEntity, TargetConflictResponse{
			Type: httpanswer.ProblemType(errCodeMemberNotEligible), Title: http.StatusText(http.StatusUnprocessableEntity), Status: http.StatusUnprocessableEntity,
			Detail: "this member cannot be given a target", Error: errCodeMemberNotEligible, Message: "this member cannot be given a target", MembershipID: ne.MembershipID,
		})
	case errors.Is(err, command.ErrSelfTarget):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeSelfModification, "you cannot set your own target")
	case errors.Is(err, command.ErrPeriodLocked):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodePeriodLocked, "a past month's targets are locked")
	case errors.Is(err, command.ErrReasonNeeded):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "a reason is required to change a past month")
	case errors.Is(err, command.ErrProductClosed):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeProductInactive, "a product line names a product that is not active")
	case errors.Is(err, command.ErrTooManyPlans):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeTooManyPlans, "at most 500 plans per save")
	case errors.Is(err, targetplan.ErrInvalidPlan):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidTargetPlan, err.Error())
	default:
		internal(w, log, r, "set targets", err)
	}
}
