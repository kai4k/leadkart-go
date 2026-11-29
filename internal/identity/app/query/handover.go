package query

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Handover statuses of [HandoverView.Status] (ADR 0077).
const (
	HandoverRunning    = "running"
	HandoverDone       = "done"
	HandoverNeedsOwner = "needs_owner"
)

// handoverKinds are the kinds of work a handover waits on before it is done.
var handoverKinds = []string{handover.KindLeads, handover.KindTasks}

// HandoverView is a leaver's latest handover with what the modules reported.
type HandoverView struct {
	ID                string
	WorkTo            membership.HandoverTo
	WorkTarget        membership.ID
	ReportsTo         membership.ID
	ReportsMoved      int
	ReportsSkipped    int
	RequestsCancelled int
	Results           []HandoverResultView

	// RequestedBy is the admin who deactivated (empty when platform staff did), Lead the leaver's
	// team lead, MovedReports who moved under the new manager and RequestsWaiting how many
	// permission requests waited on the leaver: what the digests of a finished handover tell.
	RequestedBy     membership.ID
	Lead            membership.ID
	MovedReports    []membership.ID
	RequestsWaiting int
}

// HandoverResultView is one kind's result.
type HandoverResultView struct {
	Kind      string
	Target    membership.ID
	Chosen    string
	Assigned  int
	Remaining int
}

// Status is running until every kind reported, then needs_owner when anything stayed behind,
// else done.
func (v HandoverView) Status() string {
	seen := 0
	left := false
	for _, r := range v.Results {
		if slices.Contains(handoverKinds, r.Kind) {
			seen++
		}
		if r.Remaining > 0 {
			left = true
		}
	}
	switch {
	case seen < len(handoverKinds):
		return HandoverRunning
	case left:
		return HandoverNeedsOwner
	}
	return HandoverDone
}

// HandoverReader reads a leaver's latest handover; (nil, nil) when there is none.
type HandoverReader interface {
	Latest(ctx context.Context, tenantID tenant.ID, id membership.ID) (*HandoverView, error)
	// LatestOf is Latest for a page of members in a fixed number of reads: only the members that
	// have a handover are in the answer.
	LatestOf(ctx context.Context, tenantID tenant.ID, ids []membership.ID) (map[membership.ID]*HandoverView, error)
}

// HandoverLatestReader is the one read a handover's completion needs: the leaver's latest handover.
type HandoverLatestReader interface {
	Latest(ctx context.Context, tenantID tenant.ID, id membership.ID) (*HandoverView, error)
}

// GetHandoversQuery asks for the latest handover of each of several members (a page of the list).
type GetHandoversQuery struct {
	TenantID      tenant.ID
	MembershipIDs []membership.ID
}

// GetHandoversHandler answers the latest handovers of a page of members.
type GetHandoversHandler struct{ reads HandoverReader }

// NewGetHandoversHandler wires the handler.
func NewGetHandoversHandler(r HandoverReader) GetHandoversHandler {
	if r == nil {
		panic("query: NewGetHandoversHandler reader required")
	}
	return GetHandoversHandler{reads: r}
}

// Handle returns the handover of each member that has one, keyed by member. No members, no read.
func (h GetHandoversHandler) Handle(ctx context.Context, q GetHandoversQuery) (map[membership.ID]*HandoverView, error) {
	if h.reads == nil || len(q.MembershipIDs) == 0 {
		return map[membership.ID]*HandoverView{}, nil
	}
	return h.reads.LatestOf(ctx, q.TenantID, q.MembershipIDs)
}

// GetHandoverQuery asks for a member's latest handover.
type GetHandoverQuery struct {
	TenantID     tenant.ID
	MembershipID membership.ID
}

// GetHandoverHandler answers the latest handover of a member.
type GetHandoverHandler struct{ reads HandoverReader }

// NewGetHandoverHandler wires the handler.
func NewGetHandoverHandler(r HandoverReader) GetHandoverHandler {
	if r == nil {
		panic("query: NewGetHandoverHandler reader required")
	}
	return GetHandoverHandler{reads: r}
}

// Handle returns the member's latest handover, or nil.
func (h GetHandoverHandler) Handle(ctx context.Context, q GetHandoverQuery) (*HandoverView, error) {
	if h.reads == nil { // a composition without handovers (tests) has none to show
		return nil, nil //nolint:nilnil // (nil, nil) is "no handover" by contract
	}
	return h.reads.Latest(ctx, q.TenantID, q.MembershipID)
}

// HandoverPreviewView is what a deactivation would do, for the dialog (ADR 0077).
type HandoverPreviewView struct {
	// EffectiveManager is the team lead the reports go to by default: the nearest active manager
	// above the member, else an active Company Owner; empty when there is nobody.
	EffectiveManager membership.ID
	// WorkManager is who "the team lead" means for the work: the nearest member up the chain (else a
	// Company Owner) who may take every kind of it inside the caller's scope; empty when nobody may,
	// and the work then waits for an owner.
	WorkManager   membership.ID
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
	TenantID     tenant.ID
	MembershipID membership.ID
	Actor        authority.Actor
	LeadReach    membership.HandoverReach
	TaskReach    membership.HandoverReach
}

// HandoverPlanner decides a hand-over by the deactivation's own rules (the deactivate command
// implements it), so the preview and the deactivation can never disagree (LVR-M1).
type HandoverPlanner interface {
	PlanFor(ctx context.Context, tenantID tenant.ID, id membership.ID, actor authority.Actor, leads, tasks membership.HandoverReach) (membership.PlannedHandover, error)
}

// HandoverPreviewHandler computes [HandoverPreviewView]: the plan from the deactivation's planner,
// the request counts from the requests store.
type HandoverPreviewHandler struct {
	planner  HandoverPlanner
	requests permissionrequest.Repository
}

// NewHandoverPreviewHandler wires the handler.
func NewHandoverPreviewHandler(planner HandoverPlanner, p permissionrequest.Repository) HandoverPreviewHandler {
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
	waiting, err := h.requests.ListOldestPending(ctx, q.TenantID, permissionrequest.PendingFilter{ReportsTo: q.MembershipID}, 0, 500)
	if err != nil {
		return HandoverPreviewView{}, fmt.Errorf("handover_preview: waiting: %w", err)
	}
	out.RequestsWaitingOnThem = waiting.Waiting
	return out, nil
}
