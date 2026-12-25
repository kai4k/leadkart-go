// Package ports is the analytics module's HTTP routes.
package ports

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/analytics/app"
	"github.com/leadkart/leadkart-go/internal/analytics/app/command"
	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Error codes of the activity-target routes. Wire-stable.
const (
	errCodeInvalidBody       = "invalid_body"
	errCodeUnauthenticated   = "unauthenticated"
	errCodeInternal          = "internal"
	errCodeInvalidPeriod     = "invalid_period"
	errCodeInvalidMemberID   = "invalid_membership_id"
	errCodeInvalidTargetPlan = "invalid_target_plan"
	errCodeVersionConflict   = "version_conflict"
	errCodeMemberNotFound    = "member_not_found"
	errCodeSelfModification  = "self_modification_forbidden"
	errCodeTooManyPlans      = "too_many_plans"
)

// AddRoutes registers the activity-target, performance and report routes:
//
//	GET /api/v1/analytics/activity-targets?period=   the grid (signed in; view_team adds the tree)
//	PUT /api/v1/analytics/activity-targets/{periodId}  the grid save of one month (analytics.activity_targets.manage)
//	GET /api/v1/analytics/scorecards[/{membershipId}]  the reporting tree and one member (signed in; view_team adds the tree)
//	GET /api/v1/analytics/leaderboards                 the ranking (signed in: own place; leaderboard.view names the rest)
//	GET /api/v1/analytics/growth                       the company's months (growth.view)
//	GET, POST .../export /api/v1/analytics/reports/{follow-up-compliances,rep-activities,lead-source-rois,marketplace-rois}
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator,
	exporter *tablehttp.Exporter, requests tablehttp.Requester,
) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions
	// your own figures need no permission; performanceScope decides whose else you see
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	manage := authn.RequirePermission(verifier, stampValidator, p.Analytics.ActivityTargets.Manage)
	mux.Handle("GET /api/v1/analytics/activity-targets", authn.RejectTenantScope(signedIn(handleGetActivityTargets(log, a))))
	mux.Handle("PUT /api/v1/analytics/activity-targets/{periodId}", manage(handleSetActivityTargets(log, a)))

	growth := authn.RequirePermission(verifier, stampValidator, p.Reports.Growth.View)
	mux.Handle("GET /api/v1/analytics/scorecards", authn.RejectTenantScope(signedIn(handleScorecards(log, a))))
	mux.Handle("GET /api/v1/analytics/scorecards/{membershipId}", authn.RejectTenantScope(signedIn(handleMemberScorecard(log, a))))
	mux.Handle("GET /api/v1/analytics/leaderboards", authn.RejectTenantScope(signedIn(handleLeaderboard(log, a))))
	mux.Handle("GET /api/v1/analytics/growth", authn.RejectTenantScope(growth(handleGrowth(log, a))))

	export := authn.RequirePermission(verifier, stampValidator, p.Reports.Performance.Export)
	team := authn.RequirePermission(verifier, stampValidator, p.Reports.Performance.ViewTeam)
	marketView := authn.RequirePermission(verifier, stampValidator, p.Reports.Marketplace.View)
	marketExport := authn.RequirePermission(verifier, stampValidator, p.Reports.Marketplace.Export)
	compliance := complianceReport(log, a)
	mux.Handle("GET /api/v1/analytics/reports/follow-up-compliances", authn.RejectTenantScope(signedIn(screenOf(compliance, exporter))))
	mux.Handle("POST /api/v1/analytics/reports/follow-up-compliances/export", authn.RejectTenantScope(signedIn(export(compliance.ExportHandler(exporter, requests)))))
	activity := repActivityReport(log, a)
	mux.Handle("GET /api/v1/analytics/reports/rep-activities", authn.RejectTenantScope(signedIn(screenOf(activity, exporter))))
	mux.Handle("POST /api/v1/analytics/reports/rep-activities/export", authn.RejectTenantScope(signedIn(export(activity.ExportHandler(exporter, requests)))))
	sources := leadSourceReport(log, a)
	mux.Handle("GET /api/v1/analytics/reports/lead-source-rois", authn.RejectTenantScope(team(sources.Screen(exporter))))
	mux.Handle("POST /api/v1/analytics/reports/lead-source-rois/export", authn.RejectTenantScope(team(export(sources.ExportHandler(exporter, requests)))))
	market := marketplaceReport(log, a)
	mux.Handle("GET /api/v1/analytics/reports/marketplace-rois", authn.RejectTenantScope(marketView(market.Screen(exporter))))
	mux.Handle("POST /api/v1/analytics/reports/marketplace-rois/export", authn.RejectTenantScope(marketView(marketExport(market.ExportHandler(exporter, requests)))))
}

// screenOf lets the route scanner read a screen under signedIn as a handler built from data, not as a wrapper.
func screenOf[T, Q any](r tablehttp.Report[T, Q], ex *tablehttp.Exporter) http.Handler {
	return r.Screen(ex)
}

func tenantOf(w http.ResponseWriter, r *http.Request) (tenancy.ID, bool) {
	tid, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", false
	}
	return tenancy.ID(tid), true
}

func internal(w http.ResponseWriter, log *slog.Logger, r *http.Request, what string, err error) {
	log.ErrorContext(r.Context(), "analytics: "+what, "error", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternal, "")
}

// readTargets is the one read behind the GET and the save's answer: the caller's scope decides the
// members, their reach which of them they may set.
func readTargets(ctx context.Context, a app.Application, tid tenancy.ID, period string) (ActivityTargetsResponse, error) {
	p := permission.IdentityPermissions
	scope, err := authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.Meta.TenantAdmin, ReadTeam: p.Reports.Performance.ViewTeam})
	if err != nil {
		return ActivityTargetsResponse{}, err
	}
	reach, err := targetReach(ctx, a)
	if err != nil {
		return ActivityTargetsResponse{}, err
	}
	caller := ""
	if c, ok := authn.ClaimsFromContext(ctx); ok {
		caller = c.MembershipID
	}
	v, err := a.Queries.GetActivityTargets.Handle(ctx, query.GetActivityTargetsQuery{
		TenantID: tid, CallerID: caller, Scope: scope, Reach: reach, Period: period,
	})
	if err != nil {
		return ActivityTargetsResponse{}, err
	}
	out := ActivityTargetsResponse{Period: v.Period, Months: v.Months, Members: make([]ActivityTargetsMemberDto, 0, len(v.Members))}
	for _, m := range v.Members {
		out.Members = append(out.Members, ActivityTargetsMemberDto(m))
	}
	return out, nil
}

// targetReach is whom the caller may set a target for, the sales targets' rule.
func targetReach(ctx context.Context, a app.Application) (leadscope.Reach, error) {
	p := permission.IdentityPermissions
	return authn.ResolveReach(ctx, a.LeadTeam, authn.ReachPerms{Company: p.Meta.TenantAdmin, Team: p.Analytics.ActivityTargets.Manage})
}

func handleGetActivityTargets(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOf(w, r)
		if !ok {
			return
		}
		out, err := readTargets(r.Context(), a, tid, r.URL.Query().Get("period"))
		if errors.Is(err, query.ErrInvalidPeriod) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM, or a quarter, YYYY-Qn")
			return
		}
		if err != nil {
			internal(w, log, r, "get activity targets", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// decodeStrict reads exactly one JSON object whose keys the request type knows.
func decodeStrict(w http.ResponseWriter, r *http.Request, dst *SetActivityTargetsRequest) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if _, next := dec.Token(); errors.Is(next, io.EOF) {
			return true
		}
	}
	httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body must be one JSON object of the fields this request takes")
	return false
}

func handleSetActivityTargets(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOf(w, r)
		if !ok {
			return
		}
		period := r.PathValue("periodId")
		if _, err := activitytarget.ParsePeriod(period); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPeriod, "period is a month, YYYY-MM")
			return
		}
		var req SetActivityTargetsRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		// An impersonation token's membership is the session's, not a member of the company.
		cmd := command.SetActivityTargetsCommand{TenantID: tid, Actor: memberid.ID(authn.ActorMembershipID(r.Context())), Period: period}
		for _, pl := range req.Plans {
			id, ok := authn.CanonicalID(pl.MembershipID)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMemberID, "membership_id must be a UUID")
				return
			}
			cmd.Plans = append(cmd.Plans, command.TargetPlanInput{MembershipID: id, Targets: pl.Targets, ExpectedVersion: pl.Version})
		}
		reach, err := targetReach(r.Context(), a)
		if err != nil {
			internal(w, log, r, "set activity targets: reach", err)
			return
		}
		cmd.Reach = reach
		err = a.Commands.SetActivityTargets.Handle(r.Context(), cmd)
		httpanswer.Answer(w, r, httpanswer.Mutation[ActivityTargetsResponse]{
			Log: log, What: "analytics: read activity targets after save", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { writeSetError(w, log, r, err) },
			Read: func(ctx context.Context) (ActivityTargetsResponse, error) {
				return readTargets(ctx, a, tid, period)
			},
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func writeSetError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	var (
		stale *activitytarget.StaleError
		nf    *command.MemberNotFoundError
	)
	switch {
	case errors.As(err, &stale):
		httpanswer.WriteJSON(w, http.StatusConflict, ActivityTargetRefusalResponse{
			Problem:      httpanswer.NewProblem(http.StatusConflict, errCodeVersionConflict, "the target changed since it was loaded; reload and apply the change again"),
			MembershipID: stale.MembershipID, CurrentVersion: &stale.CurrentVersion,
		})
	case errors.As(err, &nf):
		httpanswer.WriteJSON(w, http.StatusNotFound, ActivityTargetRefusalResponse{
			Problem:      httpanswer.NewProblem(http.StatusNotFound, errCodeMemberNotFound, "no such member among the people whose targets you set"),
			MembershipID: nf.MembershipID,
		})
	case errors.Is(err, activitytarget.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidTargetPlan, "a metric is unknown or negative, or a member appears twice")
	case errors.Is(err, command.ErrSelfTarget):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeSelfModification, "you may not set your own target")
	case errors.Is(err, command.ErrTooManyPlans):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeTooManyPlans, "too many members in one save")
	default:
		internal(w, log, r, "set activity targets", err)
	}
}
