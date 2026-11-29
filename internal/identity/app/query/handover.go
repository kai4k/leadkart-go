package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Handover statuses of [HandoverView.Status] (ADR 0077).
const (
	HandoverRunning    = "running"
	HandoverDone       = "done"
	HandoverNeedsOwner = "needs_owner"
)

// handoverKinds are the kinds of work a handover waits on before it is done.
var handoverKinds = []string{"leads", "tasks"}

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
	// EffectiveManager is the team lead: the nearest active manager above the member, else empty.
	EffectiveManager membership.ID
	DirectReports    int
	// PendingRequestsRaised are the member's Pending permission requests, which the deactivation cancels.
	PendingRequestsRaised int
	// RequestsWaitingOnThem are Pending requests of others that wait for this member to decide.
	RequestsWaitingOnThem int
	// AutoCandidates are the teammates auto-assign would choose from (hold the permission to work leads or tasks).
	AutoCandidates int
}

// HandoverPreviewQuery asks what deactivating a member would do.
type HandoverPreviewQuery struct {
	TenantID     tenant.ID
	MembershipID membership.ID
}

// HandoverPreviewHandler computes [HandoverPreviewView]. It reads the company's memberships once
// and the roles of the teammates once, whatever the team's size.
type HandoverPreviewHandler struct {
	memberships membership.Repository
	roles       role.Repository
	requests    permissionrequest.Repository
	now         func() time.Time
}

// NewHandoverPreviewHandler wires the handler. Nil now means time.Now.
func NewHandoverPreviewHandler(m membership.Repository, r role.Repository, p permissionrequest.Repository, now func() time.Time) HandoverPreviewHandler {
	if m == nil || r == nil || p == nil {
		panic("query: NewHandoverPreviewHandler memberships, roles and requests required")
	}
	if now == nil {
		now = time.Now
	}
	return HandoverPreviewHandler{memberships: m, roles: r, requests: p, now: now}
}

// Handle reads the preview; [membership.ErrNotFound] when the member is not in the tenant.
func (h HandoverPreviewHandler) Handle(ctx context.Context, q HandoverPreviewQuery) (HandoverPreviewView, error) {
	if q.TenantID.IsZero() || q.MembershipID.IsZero() {
		return HandoverPreviewView{}, errors.New("handover_preview: tenant and member required")
	}
	all, err := h.memberships.ListForTenant(ctx, q.TenantID)
	if err != nil {
		return HandoverPreviewView{}, fmt.Errorf("handover_preview: list members: %w", err)
	}
	byID := make(map[membership.ID]*membership.Membership, len(all))
	for _, m := range all {
		byID[m.ID()] = m
	}
	leaver, ok := byID[q.MembershipID]
	if !ok {
		return HandoverPreviewView{}, fmt.Errorf("handover_preview: %w", membership.ErrNotFound)
	}
	var out HandoverPreviewView
	cur := leaver.ReportsTo()
	for range hierarchy.MaxReportingDepth {
		up, found := byID[cur]
		if cur.IsZero() || !found {
			break
		}
		if up.Status() == membership.StatusActive {
			out.EffectiveManager = up.ID()
			break
		}
		cur = up.ReportsTo()
	}
	var mates []*membership.Membership
	for _, m := range all {
		if m.ReportsTo() == q.MembershipID {
			out.DirectReports++
		}
		if !out.EffectiveManager.IsZero() && m.ReportsTo() == out.EffectiveManager && m.ID() != q.MembershipID && m.Status() == membership.StatusActive {
			mates = append(mates, m)
		}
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
	if out.AutoCandidates, err = h.countCandidates(ctx, q.TenantID, mates); err != nil {
		return HandoverPreviewView{}, err
	}
	return out, nil
}

// countCandidates counts the teammates who hold the permission to work leads or tasks (the rule
// the deactivation's auto-assign uses), with one read of their roles.
func (h HandoverPreviewHandler) countCandidates(ctx context.Context, tenantID tenant.ID, mates []*membership.Membership) (int, error) {
	var roleIDs []role.ID
	for _, m := range mates {
		roleIDs = append(roleIDs, m.RoleAssignments()...)
	}
	byID := make(map[role.ID]*role.Role)
	if len(roleIDs) > 0 {
		loaded, err := h.roles.GetByIDsIncludingInactive(ctx, tenantID, slices.Compact(slices.Sorted(slices.Values(roleIDs))))
		if err != nil {
			return 0, fmt.Errorf("handover_preview: roles: %w", err)
		}
		for _, r := range loaded {
			byID[r.ID()] = r
		}
	}
	n := 0
	now := h.now()
	for _, m := range mates {
		var live []*role.Role
		for _, id := range m.RoleAssignments() {
			if r, ok := byID[id]; ok && r.IsActive() {
				live = append(live, r)
			}
		}
		for _, p := range m.EffectivePermissions(live, now) {
			if name := p.Name(); name == permission.IdentityPermissions.Crm.Leads.Manage || name == permission.IdentityPermissions.Tasks.WorkItems.Manage {
				n++
				break
			}
		}
	}
	return n, nil
}
