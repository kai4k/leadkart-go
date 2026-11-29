package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrHandoverAssigneeNotEligible surfaces when the member the admin named to receive a leaver's
// work is not an active member of the company other than the leaver. Wire: 422 assignee_not_eligible.
// Only the plan's own input is refused (ADR 0077); the deactivation writes nothing.
var ErrHandoverAssigneeNotEligible = errors.New("deactivate_user: the member to hand the work to must be active in this company and not the leaver")

// Kinds of work a handover moves, and how a receiver was chosen (ADR 0077).
const (
	HandoverKindLeads = "leads"
	HandoverKindTasks = "tasks"
	// ChosenFallback: the named receiver could not take the work when it ran, the work stayed with
	// the team lead's custody.
	ChosenFallback = "fallback"
)

// HandoverRequest is what the admin chose in the deactivate dialog (ADR 0077).
type HandoverRequest struct {
	// WorkTo is who the work goes to; empty means the team lead.
	WorkTo membership.HandoverTo
	// WorkMemberID is the receiver when WorkTo is member.
	WorkMemberID membership.ID
	// ReportsToID is the new manager of the leaver's direct reports; zero means the team lead.
	ReportsToID membership.ID
}

// HandoverRecord is the row one deactivation writes (identity.member_handovers).
type HandoverRecord struct {
	ID                string
	TenantID          tenant.ID
	MembershipID      membership.ID
	RequestedBy       membership.ID
	Reason            string
	WorkTo            membership.HandoverTo
	WorkTarget        membership.ID
	ReportsTo         membership.ID
	ReportsMoved      int
	ReportsSkipped    int
	RequestsCancelled int
	At                time.Time
}

// HandoverResult is what one module did with one kind of work.
type HandoverResult struct {
	HandoverID string
	TenantID   tenant.ID
	Kind       string
	Target     membership.ID
	Chosen     string
	Assigned   int
	Remaining  int
	At         time.Time
}

// HandoverStore writes handovers and their results. Insert joins the deactivation's transaction.
type HandoverStore interface {
	Insert(ctx context.Context, h HandoverRecord) error
	InsertResult(ctx context.Context, r HandoverResult) error
}

// HandoverDeps are what a deactivation needs to carry a plan (ADR 0077).
type HandoverDeps struct {
	Requests permissionrequest.Repository
	Transfer TransferReportsHandler
	Store    HandoverStore
	NewID    func() string
}

// WithHandover returns the handler with the pieces a handover plan needs. A handler without them
// deactivates and ignores the plan; the composition root always wires them.
func (h DeactivateUserHandler) WithHandover(d HandoverDeps) DeactivateUserHandler {
	if d.Requests == nil || d.Store == nil || d.NewID == nil {
		panic("command: DeactivateUserHandler.WithHandover requests, store and id factory required")
	}
	h.handover = &d
	return h
}

// handoverOutcome is what the deactivation settled in its own transaction.
type handoverOutcome struct {
	plan      membership.HandoverPlan
	reportsTo membership.ID
}

// resolveHandover validates the admin's choice and builds the plan the event carries, before
// anything is written. It reads the leaver's team lead (the effective manager, else an active
// Company Owner), checks a named receiver, and for auto lists the teammates that hold the
// permission to work each kind.
func (h DeactivateUserHandler) resolveHandover(ctx context.Context, cmd DeactivateUserCommand, actor authority.Actor, leaver *membership.Membership, now time.Time) (membership.HandoverPlan, error) {
	req := *cmd.Handover
	if req.WorkTo == "" {
		req.WorkTo = membership.HandoverToManager
	}
	if !req.WorkTo.Valid() {
		return membership.HandoverPlan{}, fmt.Errorf("%w: unknown handover target %q", ErrHandoverAssigneeNotEligible, req.WorkTo)
	}
	lead, err := h.handover.Transfer.defaultManager(ctx, cmd.TenantID, leaver, now)
	if err != nil {
		return membership.HandoverPlan{}, err
	}
	plan := membership.HandoverPlan{ID: h.handover.NewID(), To: req.WorkTo, Target: lead}
	if !actor.MembershipID().IsZero() {
		plan.RequestedBy = actor.MembershipID()
	}
	switch req.WorkTo {
	case membership.HandoverToMember:
		if req.WorkMemberID.IsZero() || req.WorkMemberID == leaver.ID() {
			return membership.HandoverPlan{}, ErrHandoverAssigneeNotEligible
		}
		_, mem, err := h.w.facts.memberByID(ctx, cmd.TenantID, req.WorkMemberID, now)
		if errors.Is(err, membership.ErrNotFound) || (err == nil && !mem.IsActive()) {
			return membership.HandoverPlan{}, ErrHandoverAssigneeNotEligible
		}
		if err != nil {
			return membership.HandoverPlan{}, err
		}
		plan.Target = req.WorkMemberID
	case membership.HandoverToAuto:
		if plan.LeadCands, plan.TaskCands, err = h.autoCandidates(ctx, cmd.TenantID, lead, leaver.ID(), now); err != nil {
			return membership.HandoverPlan{}, err
		}
	}
	return plan, nil
}

// autoCandidates are the leaver's teammates (the team lead's other direct reports) who are active
// and hold, through a role or an override, the permission to work leads and tasks.
func (h DeactivateUserHandler) autoCandidates(ctx context.Context, tenantID tenant.ID, lead, leaver membership.ID, now time.Time) (leads, tasks []membership.ID, err error) {
	mates, err := h.w.facts.memberships.ListDirectReports(ctx, tenantID, lead)
	if err != nil {
		return nil, nil, fmt.Errorf("list teammates: %w", err)
	}
	for _, m := range mates {
		if m.ID() == leaver || m.Status() != membership.StatusActive {
			continue
		}
		mem, roles, err := h.w.facts.project(ctx, tenantID, m, now)
		if err != nil {
			if errors.Is(err, ErrMemberRolesInconsistent) {
				continue
			}
			return nil, nil, err
		}
		if !mem.IsActive() {
			continue
		}
		live := make([]*role.Role, 0, len(roles))
		for _, r := range roles {
			if r.IsActive() {
				live = append(live, r)
			}
		}
		held := make(map[string]bool)
		for _, p := range permissionNames(m.EffectivePermissions(live, now)) {
			held[p] = true
		}
		if held[permission.IdentityPermissions.Crm.Leads.Manage] {
			leads = append(leads, m.ID())
		}
		if held[permission.IdentityPermissions.Tasks.WorkItems.Manage] {
			tasks = append(tasks, m.ID())
		}
	}
	return leads, tasks, nil
}

// moveReports re-parents the leaver's direct reports under the chosen manager (default the team
// lead) by the TransferReports rules. A leaver with no reports moves nothing and needs no manager.
func (h DeactivateUserHandler) moveReports(ctx context.Context, cmd DeactivateUserCommand, actor authority.Actor, reason string, now time.Time) (TransferReportsResult, membership.ID, error) {
	reports, err := h.w.facts.memberships.ListDirectReports(ctx, cmd.TenantID, cmd.MembershipID)
	if err != nil {
		return TransferReportsResult{}, "", fmt.Errorf("list direct reports: %w", err)
	}
	if len(reports) == 0 {
		return TransferReportsResult{}, "", nil
	}
	res, err := h.handover.Transfer.transferWithin(ctx, TransferReportsCommand{
		TenantID: cmd.TenantID, FromMembershipID: cmd.MembershipID, NewManagerID: cmd.Handover.ReportsToID,
		Reason: reason, Actor: actor,
	}, actor, now)
	return res, res.NewManager, err
}

// handoverReason is the reason every row of the handover carries.
func handoverReason(reason string) string {
	r := "Left the company: " + strings.TrimSpace(reason)
	if len(r) > 500 {
		r = r[:500]
	}
	return r
}
