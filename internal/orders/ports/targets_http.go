package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/decide"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// Error codes of the sales-targets routes. Wire-stable.
const (
	errCodeInvalidPeriod         = "invalid_period"
	errCodeInvalidMemberID       = "invalid_membership_id"
	errCodeTargetNotFound        = "target_not_found"
	errCodeMemberNotFound        = "member_not_found"
	errCodeTargetVersionConflict = "target_version_conflict"
	errCodeMemberNotEligible     = "member_not_eligible"
	errCodePeriodLocked          = "period_locked"
	errCodeSelfModification      = "self_modification_forbidden"
	errCodeTooManyPlans          = "too_many_plans"
	errCodeTooManyPeriods        = "too_many_periods"
	errCodeInvalidTargetPlan     = "invalid_target_plan"
)

// AddTargetRoutes registers the sales-target routes (api/v1/sales-targets):
//
//	GET /api/v1/sales-targets[?from=&to=][&member=me]          the board (orders.orders.read, under the orders scope)
//	PUT /api/v1/sales-targets                                    plans of up to three months, together (orders.targets.manage)
//	PUT /api/v1/sales-targets/{periodId}                         the grid save of one month (orders.targets.manage)
//	GET /api/v1/sales-targets/{membershipId}/{periodId}/history  the trail (orders.orders.read, under the scope)
func AddTargetRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions.Orders
	read := authn.RequirePermission(verifier, stampValidator, p.Orders.Read)
	manage := authn.RequirePermission(verifier, stampValidator, p.Targets.Manage)
	mux.Handle("GET /api/v1/sales-targets", read(handleGetTargets(log, a)))
	mux.Handle("PUT /api/v1/sales-targets", manage(handleSetTargetMonths(log, a)))
	mux.Handle("PUT /api/v1/sales-targets/{periodId}", manage(handleSetTargets(log, a)))
	mux.Handle("GET /api/v1/sales-targets/{membershipId}/{periodId}/history", read(handleTargetHistory(log, a)))
}

// TargetReach is whom the caller may set a sales target for (ADR 0069/0075/0076): the
// members under them in the reporting tree for a holder of orders.targets.manage; every member
// they strictly outrank for the Owner and Administrator tier (tenant.admin); any member for
// platform staff. Never themselves, and a read scope (orders.orders.read_all) widens nothing.
// The Home's "targets to set" row resolves the same reach.
func TargetReach(ctx context.Context, team decide.TeamReader) (leadscope.Reach, error) {
	p := permission.IdentityPermissions
	return authn.ResolveReach(ctx, team, authn.ReachPerms{Company: p.Meta.TenantAdmin, Team: p.Orders.Targets.Manage})
}

func targetNodeDto(n query.TargetNodeView) SalesTargetNodeDto {
	d := SalesTargetNodeDto{
		MembershipID: n.MembershipID, PersonID: n.PersonID, Name: n.Name, Active: n.Active, ReportsTo: n.ReportsTo, Depth: n.Depth,
		TargetPaise: n.TargetPaise, AchievedPaise: n.AchievedPaise, TeamTargetPaise: n.TeamTargetPaise,
		TeamAchievedPaise: n.TeamAchievedPaise, Version: n.Version, CanSet: n.CanSet,
		Products: make([]SalesTargetProductDto, 0, len(n.Products)),
	}
	for _, pr := range n.Products {
		d.Products = append(d.Products, SalesTargetProductDto{ProductID: pr.ProductID, Name: pr.Name, TargetQty: pr.TargetQty, SoldQty: pr.SoldQty})
	}
	return d
}

func targetsDto(v query.TargetsView) SalesTargetsResponse {
	out := SalesTargetsResponse{
		Basis: v.Basis, From: v.From, To: v.To, AsOf: v.AsOf.Format(time.RFC3339),
		CurrentPeriod: v.CurrentPeriod, CurrentDay: v.CurrentDay, Nodes: make([]SalesTargetNodeDto, 0, len(v.Nodes)),
	}
	for _, n := range v.Nodes {
		out.Nodes = append(out.Nodes, targetNodeDto(n))
	}
	return out
}

// readTargets is the one read behind the GET and both saves' answers: the caller's orders
// scope decides the members, their reach which of them they may set.
func readTargets(ctx context.Context, a app.Application, tid tenant.ID, from, to string, onlyMe bool) (SalesTargetsResponse, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return SalesTargetsResponse{}, err
	}
	reach, err := TargetReach(ctx, a.LeadTeam)
	if err != nil {
		return SalesTargetsResponse{}, err
	}
	caller := ""
	if c, ok := authn.ClaimsFromContext(ctx); ok {
		caller = c.MembershipID
	}
	v, err := a.Queries.GetTargets.Handle(ctx, query.GetTargetsQuery{
		TenantID: tid, CallerID: caller, Scope: scope, Reach: reach, From: from, To: to, OnlyCaller: onlyMe,
	})
	if err != nil {
		return SalesTargetsResponse{}, err
	}
	out := targetsDto(v)
	// the save's past-month rule (command.checkPeriods): a company-wide reach reopens a past month
	out.MayEditPast = reach.Company()
	return out, nil
}

func handleGetTargets(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		from, to := q.Get("from"), q.Get("to")
		if (from == "") != (to == "") {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "from and to are months, YYYY-MM, given together (neither is this month)")
			return
		}
		board, err := readTargets(r.Context(), a, tid, from, to, q.Get("member") == "me")
		if errors.Is(err, query.ErrInvalidPeriod) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "from and to are months, YYYY-MM, at most twelve apart")
			return
		}
		if err != nil {
			internal(w, log, r, "get targets", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, board)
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

// handleSetTargets is the grid save of one month (the path's).
func handleSetTargets(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		period, err := targetplan.ParsePeriod(r.PathValue("periodId"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM")
			return
		}
		var req SetSalesTargetsRequest
		if !decode(w, r, &req) {
			return
		}
		plans := make([]SetSalesTargetMonthPlan, 0, len(req.Plans))
		for _, pl := range req.Plans {
			plans = append(plans, SetSalesTargetMonthPlan{Period: period.String(), SetSalesTargetPlan: pl})
		}
		setTargets(w, r, log, a, req.Reason, plans)
	})
}

// handleSetTargetMonths is the save across months: a quarter spread over its months, all of
// them or none.
func handleSetTargetMonths(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req SetSalesTargetMonthsRequest
		if !decode(w, r, &req) {
			return
		}
		for _, pl := range req.Plans {
			if _, err := targetplan.ParsePeriod(pl.Period); err != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM")
				return
			}
		}
		setTargets(w, r, log, a, req.Reason, req.Plans)
	})
}

// setTargets runs one save and answers it (ADR 0074): 200 with the board of the months saved
// (the first to the last), exactly as GET /sales-targets?from=&to= returns it to this caller,
// to a caller who passes that GET's gate (orders.orders.read); otherwise 204.
func setTargets(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, reason string, plans []SetSalesTargetMonthPlan) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	cmd, ok := setTargetsCommand(w, r, tid, reason, plans)
	if !ok {
		return
	}
	reach, err := TargetReach(r.Context(), a.LeadTeam)
	if err != nil {
		internal(w, log, r, "set targets: reach", err)
		return
	}
	cmd.Reach = reach
	err = a.Commands.SetTargets.Handle(r.Context(), cmd)
	from, to := periodSpan(plans)
	httpanswer.Answer(w, r, httpanswer.Mutation[SalesTargetsResponse]{
		Log: log, What: "orders: read targets after save", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { writeTargetsError(w, log, r, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Orders.Read)
		},
		Read: func(ctx context.Context) (SalesTargetsResponse, error) {
			return readTargets(ctx, a, tid, from, to, false)
		},
		WriteJSON: httpanswer.WriteJSON,
	})
}

// periodSpan is the first and the last month a save names (YYYY-MM orders as text).
func periodSpan(plans []SetSalesTargetMonthPlan) (string, string) {
	if len(plans) == 0 {
		return "", ""
	}
	periods := make([]string, 0, len(plans))
	for _, pl := range plans {
		periods = append(periods, pl.Period)
	}
	return slices.Min(periods), slices.Max(periods)
}

// setTargetsCommand maps the plans; a malformed id is answered 400 and reported as !ok.
func setTargetsCommand(w http.ResponseWriter, r *http.Request, tid tenant.ID, reason string, plans []SetSalesTargetMonthPlan) (command.SetTargetsCommand, bool) {
	cmd := command.SetTargetsCommand{TenantID: tid, Reason: reason}
	// An impersonation token's membership is the session's, not a member of the company:
	// the operator is named by the act claim and the plan keeps no member as its author.
	if m := authn.ActorMembershipID(r.Context()); m != "" {
		cmd.Actor = membership.ID(m)
	} else if c, ok := authn.ClaimsFromContext(r.Context()); ok && c.Act != nil {
		cmd.ActSub = c.Act.Sub
	}
	for _, pl := range plans {
		id, ok := authn.CanonicalID(pl.MembershipID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMemberID, "membership_id must be a UUID")
			return command.SetTargetsCommand{}, false
		}
		in := command.TargetPlanInput{MembershipID: id, Period: pl.Period, ValuePaise: pl.ValuePaise, ExpectedVersion: pl.ExpectedVersion}
		if pl.Lines != nil {
			lines := make([]command.TargetLineInput, 0, len(*pl.Lines))
			for _, l := range *pl.Lines {
				pid, ok := authn.CanonicalID(l.ProductID)
				if !ok {
					httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "product_id must be a UUID")
					return command.SetTargetsCommand{}, false
				}
				lines = append(lines, command.TargetLineInput{ProductID: pid, Quantity: l.Quantity})
			}
			in.Lines = &lines
		}
		cmd.Plans = append(cmd.Plans, in)
	}
	return cmd, true
}

// refusal is a target refusal that names what is at fault (RFC 9457 extension members).
func refusal(status int, code, message string) TargetRefusalResponse {
	return TargetRefusalResponse{Problem: httpanswer.NewProblem(status, code, message)}
}

func writeTargetsError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	var (
		vc *command.VersionConflictError
		nf *command.MemberNotFoundError
		ne *command.NotEligibleError
		pi *command.ProductInactiveError
	)
	switch {
	case errors.As(err, &vc):
		body := refusal(http.StatusConflict, errCodeTargetVersionConflict, "the target changed since it was loaded; reload and apply the change again")
		body.MembershipID, body.Period, body.CurrentVersion = vc.MembershipID, vc.Period, &vc.CurrentVersion
		httpanswer.WriteJSON(w, http.StatusConflict, body)
	case errors.As(err, &nf):
		body := refusal(http.StatusNotFound, errCodeMemberNotFound, "no such member among the people whose targets you set")
		body.MembershipID = nf.MembershipID
		httpanswer.WriteJSON(w, http.StatusNotFound, body)
	case errors.As(err, &ne):
		body := refusal(http.StatusUnprocessableEntity, errCodeMemberNotEligible, "this member has left and has no target for the month; a new one cannot be given")
		body.MembershipID = ne.MembershipID
		httpanswer.WriteJSON(w, http.StatusUnprocessableEntity, body)
	case errors.As(err, &pi):
		body := refusal(http.StatusUnprocessableEntity, errCodeProductInactive, "a product line names a product that is not active; remove the line")
		body.ProductID = pi.ProductID
		httpanswer.WriteJSON(w, http.StatusUnprocessableEntity, body)
	case errors.Is(err, command.ErrSelfTarget):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeSelfModification, "you cannot set your own target")
	case errors.Is(err, command.ErrPeriodLocked):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodePeriodLocked, "a past month's targets are locked")
	case errors.Is(err, command.ErrReasonNeeded):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "a reason is required to change a past month")
	case errors.Is(err, command.ErrTooManyPlans):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeTooManyPlans, "at most 500 plans per save")
	case errors.Is(err, command.ErrTooManyPeriods):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeTooManyPeriods, "at most three months per save")
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, targetplan.ErrInvalidPeriod):
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM")
	case errors.Is(err, targetplan.ErrInvalidPlan):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidTargetPlan, err.Error())
	default:
		internal(w, log, r, "set targets", err)
	}
}
