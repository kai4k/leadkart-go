package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

// Handover statuses of [HandoverView.StatusAt] (ADR 0077).
const (
	HandoverRunning    = "running"
	HandoverDone       = "done"
	HandoverNeedsOwner = "needs_owner"
	// HandoverNeedsAttention: a kind has not reported within [HandoverStallAfter] of the hand-over (or
	// of its latest retry). Terminal until someone retries it (LVR-I4); a late report still settles it.
	HandoverNeedsAttention = "needs_attention"
)

// HandoverStallAfter bounds how long a hand-over may read running (common/handover.StallAfter, the one
// bound the retry uses too).
const HandoverStallAfter = handover.StallAfter

// handoverKinds are the kinds of work a handover waits on before it is done.
var handoverKinds = []string{handover.KindLeads, handover.KindTasks}

// HandoverView is a leaver's latest handover with what the modules reported.
type HandoverView struct {
	ID                string
	WorkTo            membership.HandoverTo
	WorkTarget        memberid.ID
	ReportsTo         memberid.ID
	ReportsMoved      int
	ReportsSkipped    int
	RequestsCancelled int
	Results           []HandoverResultView

	// RequestedBy is the admin who deactivated (empty when platform staff did), Lead the leaver's
	// team lead, MovedReports who moved under the new manager, RequestsWaiting how many permission
	// requests waited on the leaver and RequestsMoved how many of them went with the moved reports to
	// their new manager (the rest wait on the team lead): what the digests of a finished handover tell.
	RequestedBy     memberid.ID
	Lead            memberid.ID
	MovedReports    []memberid.ID
	RequestsWaiting int
	RequestsMoved   int

	// CreatedAt is when the deactivation wrote the hand-over, LastRetryAt when it was last retried (zero:
	// never): the status bound runs from the later. Plan is the plan as the event carried it (JSON), which
	// a retry re-sends. State is the status a query answered, decided at its own clock ([HandoverView.StatusAt]).
	CreatedAt   time.Time
	LastRetryAt time.Time
	Plan        []byte
	State       string
}

// HandoverResultView is one kind's result.
type HandoverResultView struct {
	Kind      string
	Target    memberid.ID
	Chosen    string
	Assigned  int
	Remaining int
}

// MissingKinds are the kinds of work that have not reported yet.
func (v HandoverView) MissingKinds() []string {
	var out []string
	for _, k := range handoverKinds {
		if !slices.ContainsFunc(v.Results, func(r HandoverResultView) bool { return r.Kind == k }) {
			out = append(out, k)
		}
	}
	return out
}

// Reported reports whether every kind of work has reported (the completion's condition).
func (v HandoverView) Reported() bool { return len(v.MissingKinds()) == 0 }

// StatusAt is the status at now: once every kind reported, needs_owner when anything stayed behind,
// else done; before that running, until [HandoverStallAfter] has passed since the hand-over (or its
// latest retry), then needs_attention (LVR-I4: never running for ever).
func (v HandoverView) StatusAt(now time.Time) string {
	if !v.Reported() {
		since := v.CreatedAt
		if v.LastRetryAt.After(since) {
			since = v.LastRetryAt
		}
		if !since.IsZero() && now.Sub(since) >= HandoverStallAfter {
			return HandoverNeedsAttention
		}
		return HandoverRunning
	}
	if slices.ContainsFunc(v.Results, func(r HandoverResultView) bool { return r.Remaining > 0 }) {
		return HandoverNeedsOwner
	}
	return HandoverDone
}

// HandoverReader reads a leaver's latest handover; (nil, nil) when there is none.
type HandoverReader interface {
	Latest(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (*HandoverView, error)
	// LatestOf is Latest for a page of members in a fixed number of reads: only the members that
	// have a handover are in the answer.
	LatestOf(ctx context.Context, tenantID tenancy.ID, ids []memberid.ID) (map[memberid.ID]*HandoverView, error)
}

// HandoverLatestReader is the one read a handover's completion needs: the leaver's latest handover.
type HandoverLatestReader interface {
	Latest(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (*HandoverView, error)
}

// GetHandoversQuery asks for the latest handover of each of several members (a page of the list).
type GetHandoversQuery struct {
	TenantID      tenancy.ID
	MembershipIDs []memberid.ID
}

// GetHandoversHandler answers the latest handovers of a page of members.
type GetHandoversHandler struct {
	reads HandoverReader
	now   func() time.Time
}

// NewGetHandoversHandler wires the handler. Nil now means time.Now.
func NewGetHandoversHandler(r HandoverReader, now func() time.Time) GetHandoversHandler {
	if r == nil {
		panic("query: NewGetHandoversHandler reader required")
	}
	if now == nil {
		panic("query: NewGetHandoversHandler now required")
	}
	return GetHandoversHandler{reads: r, now: now}
}

// Handle returns the handover of each member that has one, keyed by member, each with its status at
// the handler's clock. No members, no read.
func (h GetHandoversHandler) Handle(ctx context.Context, q GetHandoversQuery) (map[memberid.ID]*HandoverView, error) {
	if h.reads == nil || len(q.MembershipIDs) == 0 {
		return map[memberid.ID]*HandoverView{}, nil
	}
	out, err := h.reads.LatestOf(ctx, q.TenantID, q.MembershipIDs)
	now := h.now()
	for _, v := range out {
		v.State = v.StatusAt(now)
	}
	return out, err
}

// GetHandoverQuery asks for a member's latest handover.
type GetHandoverQuery struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
}

// GetHandoverHandler answers the latest handover of a member.
type GetHandoverHandler struct {
	reads HandoverReader
	now   func() time.Time
}

// NewGetHandoverHandler wires the handler. Nil now means time.Now.
func NewGetHandoverHandler(r HandoverReader, now func() time.Time) GetHandoverHandler {
	if r == nil {
		panic("query: NewGetHandoverHandler reader required")
	}
	if now == nil {
		panic("query: NewGetHandoverHandler now required")
	}
	return GetHandoverHandler{reads: r, now: now}
}

// Handle returns the member's latest handover with its status at the handler's clock, or nil.
func (h GetHandoverHandler) Handle(ctx context.Context, q GetHandoverQuery) (*HandoverView, error) {
	if h.reads == nil { // a composition without handovers (tests) has none to show
		return nil, nil //nolint:nilnil // (nil, nil) is "no handover" by contract
	}
	v, err := h.reads.Latest(ctx, q.TenantID, q.MembershipID)
	if v != nil {
		v.State = v.StatusAt(h.now())
	}
	return v, err
}

// HandoverPreviewView is what a deactivation would do, for the dialog (ADR 0077).
type HandoverPreviewView struct {
	// EffectiveManager is the team lead the reports go to by default: the nearest active manager
	// above the member, else an active Company Owner; empty when there is nobody.
	EffectiveManager memberid.ID
	// WorkManager is who "the team lead" means for the work: the nearest member up the chain (else a
	// Company Owner) who may take every kind of it inside the caller's scope; empty when nobody may,
	// and the work then waits for an owner.
	WorkManager   memberid.ID
	DirectReports int
	// PendingRequestsRaised are the member's Pending permission requests, which the deactivation cancels.
	PendingRequestsRaised int
	// RequestsWaitingOnThem are Pending requests of others that wait for this member to decide.
	RequestsWaitingOnThem int
	// AutoCandidates are the teammates auto-assign would choose from (may take leads or tasks).
	AutoCandidates int
}

// HandoverPreviewQuery asks what deactivating a member would do. Actor and the reaches are the
// caller's, as for the deactivation itself: the preview is refused as the deactivation would be.
type HandoverPreviewQuery struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	Actor        authority.Actor
	LeadReach    membership.HandoverReach
	TaskReach    membership.HandoverReach
}

// HandoverPlanner decides a hand-over by the deactivation's own rules (the deactivate command
// implements it), so the preview and the deactivation can never disagree (LVR-M1).
type HandoverPlanner interface {
	PlanFor(ctx context.Context, tenantID tenancy.ID, id memberid.ID, actor authority.Actor, leads, tasks membership.HandoverReach) (membership.PlannedHandover, error)
}

// HandoverPreviewHandler computes [HandoverPreviewView]: the plan from the deactivation's planner,
// the request counts from the requests store.
type HandoverPreviewHandler struct {
	planner  HandoverPlanner
	requests HandoverRequestReadModel
}

// NewHandoverPreviewHandler wires the handler.
func NewHandoverPreviewHandler(planner HandoverPlanner, p HandoverRequestReadModel) HandoverPreviewHandler {
	if planner == nil || p == nil {
		panic("query: NewHandoverPreviewHandler planner and requests required")
	}
	return HandoverPreviewHandler{planner: planner, requests: p}
}

// Handle reads the preview. A member not in the tenant, or one the caller may not deactivate, is
// refused as the deactivation refuses it.
func (h HandoverPreviewHandler) Handle(ctx context.Context, q HandoverPreviewQuery) (HandoverPreviewView, error) {
	if q.TenantID.IsZero() || q.MembershipID.IsZero() {
		return HandoverPreviewView{}, errors.New("handover_preview: tenant and member required")
	}
	plan, err := h.planner.PlanFor(ctx, q.TenantID, q.MembershipID, q.Actor, q.LeadReach, q.TaskReach)
	if err != nil {
		return HandoverPreviewView{}, err
	}
	out := HandoverPreviewView{
		EffectiveManager: plan.TeamLead, WorkManager: plan.WorkManager,
		DirectReports: plan.DirectReports, AutoCandidates: plan.AutoCandidates,
	}
	pending, err := h.requests.GetPendingForMembership(ctx, q.TenantID, q.MembershipID)
	if err != nil {
		return HandoverPreviewView{}, fmt.Errorf("handover_preview: pending: %w", err)
	}
	out.PendingRequestsRaised = len(pending)
	waiting, err := h.requests.ListOldestPending(ctx, q.TenantID, permissionrequest.PendingFilter{ReportsTo: q.MembershipID}, 0, permissionrequest.HandoverCountWindow)
	if err != nil {
		return HandoverPreviewView{}, fmt.Errorf("handover_preview: waiting: %w", err)
	}
	out.RequestsWaitingOnThem = waiting.Waiting
	return out, nil
}
