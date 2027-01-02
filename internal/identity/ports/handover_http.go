package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// parseHandoverRequest turns the dialog's choice into the command's; an absent body means the team
// lead (ADR 0077). A malformed id or an unknown target is a 400 with nothing written.
func parseHandoverRequest(w http.ResponseWriter, in *HandoverRequestDto) (*command.HandoverRequest, bool) {
	out := &command.HandoverRequest{WorkTo: membership.HandoverToManager}
	if in == nil {
		return out, true
	}
	if in.Work.To != "" {
		to := membership.HandoverTo(in.Work.To)
		if !to.Valid() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "handover.work.to must be manager, member or auto")
			return nil, false
		}
		out.WorkTo = to
	}
	for _, f := range []struct {
		raw string
		dst *memberid.ID
		key string
	}{
		{in.Work.MembershipID, &out.WorkMemberID, "handover.work.membership_id"},
		{in.ReportsToMembershipID, &out.ReportsToID, "handover.reports_to_membership_id"},
	} {
		if f.raw == "" {
			continue
		}
		id, ok := authn.CanonicalID(f.raw)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, f.key+" must be a UUID")
			return nil, false
		}
		*f.dst = memberid.ID(id)
	}
	if out.WorkTo == membership.HandoverToMember && out.WorkMemberID.IsZero() {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "handover.work.membership_id is required when handover.work.to is member")
		return nil, false
	}
	return out, true
}

// handoverReaches are the caller's write scopes for leads and tasks, read from their permissions as
// the member picker reads them (ADR 0076 W5): a hand-over never moves work outside them.
func handoverReaches(ctx context.Context) (leads, tasks membership.HandoverReach) {
	l, w := permission.IdentityPermissions.Crm.Leads, permission.IdentityPermissions.Tasks.WorkItems
	reach := func(p leadscope.Perms) membership.HandoverReach {
		in, _ := authn.LeadScopeInput(ctx, p)
		return membership.HandoverReach{All: in.All, Team: in.Team}
	}
	return reach(leadscope.Perms{ReadAll: l.ReadAll, ReadTeam: l.ReadTeam}), reach(leadscope.Perms{ReadAll: w.ReadAll, ReadTeam: w.ReadTeam})
}

// attachHandovers puts each departed member's latest handover on their row of a list page, so the
// list can flag work still waiting for an owner: one batched read for the whole page (never one per
// row), and none when the page holds nobody who left (the default, active listing).
func attachHandovers(ctx context.Context, a app.Application, tid tenancy.ID, users []UserDto) error {
	var left []memberid.ID
	for _, u := range users {
		if u.Status == membership.StatusLeft.String() {
			left = append(left, memberid.ID(u.MembershipID))
		}
	}
	if len(left) == 0 {
		return nil
	}
	handovers, err := a.Queries.GetHandovers.Handle(ctx, query.GetHandoversQuery{TenantID: tid, MembershipIDs: left})
	if err != nil {
		return err
	}
	for i := range users {
		users[i].Handover = projectHandoverToDto(handovers[memberid.ID(users[i].MembershipID)])
	}
	return nil
}

// projectHandoverToDto is the wire form of a leaver's handover; nil for none.
func projectHandoverToDto(v *query.HandoverView) *UserHandoverDto {
	if v == nil {
		return nil
	}
	out := &UserHandoverDto{
		ID: v.ID, Status: v.State, RequestsCancelled: v.RequestsCancelled,
		Reports: HandoverReportsDto{To: v.ReportsTo.String(), Moved: v.ReportsMoved, Skipped: v.ReportsSkipped},
		Work:    make([]HandoverWorkResultDto, 0, len(v.Results)),
	}
	for _, r := range v.Results {
		out.Work = append(out.Work, HandoverWorkResultDto{Kind: r.Kind, To: r.Target.String(), Chosen: r.Chosen, Assigned: r.Assigned, Left: r.Remaining})
	}
	return out
}

// handleRetryHandover serves POST /users/{userId}/handover-retries (LVR-I4): re-send a leaver's
// hand-over that needs attention to the kinds of work that never reported. Idempotent: a hand-over that
// is running, settled or just retried is answered as it is. ADR 0074: 200 the member, else 204.
func handleRetryHandover(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.RetryHandover.Handle(r.Context(), command.RetryHandoverCommand{
			TenantID: tenancy.ID(tid), MembershipID: id, Actor: query.AuthorityFrom(r.Context()),
		})
		if errors.Is(err, command.ErrNoHandover) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeHandoverNotFound, "this member has no hand-over")
			return
		}
		writeUserResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// handleGetHandoverPreview serves GET /users/{userId}/handover-previews: what deactivating the
// member would do. It is gated like the deactivation itself.
func handleGetHandoverPreview(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		leads, tasks := handoverReaches(r.Context())
		v, err := a.Queries.HandoverPreview.Handle(r.Context(), query.HandoverPreviewQuery{
			TenantID: tenancy.ID(tid), MembershipID: id, Actor: query.AuthorityFrom(r.Context()), LeadReach: leads, TaskReach: tasks,
		})
		if err != nil {
			// refused exactly as the deactivation would refuse it: 404 for a member not here, 403 by rank
			writeUserMutationError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, HandoverPreviewDto{
			EffectiveManager: v.EffectiveManager.String(), WorkManager: v.WorkManager.String(), DirectReports: v.DirectReports,
			PendingRequestsRaised: v.PendingRequestsRaised, RequestsWaitingOnThem: v.RequestsWaitingOnThem,
			AutoCandidates: v.AutoCandidates,
		})
	})
}
