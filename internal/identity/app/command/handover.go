package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ErrHandoverAssigneeNotEligible surfaces when the member the admin named to receive a leaver's
// work is not an active member of the company other than the leaver. Wire: 422 assignee_not_eligible.
// Only the plan's own input is refused (ADR 0077); the deactivation writes nothing.
var ErrHandoverAssigneeNotEligible = errors.New("deactivate_user: the member to hand the work to must be active in this company and not the leaver")

// ErrHandoverAssigneeLacksPermission surfaces when the member named to receive a leaver's work is
// active but cannot work every kind of record the leaver may hold (crm.leads.manage and
// tasks.work_items.manage). Wire: 422 assignee_not_eligible with a field error on the member.
var ErrHandoverAssigneeLacksPermission = errors.New("deactivate_user: the member to hand the work to lacks the permission to work leads and tasks")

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
	// Lead is the leaver's team lead; MovedReports are the direct reports that moved under the new
	// manager; RequestsWaiting counts the permission requests that waited on the leaver. They are what
	// the digests of the finished handover need (ADR 0077).
	Lead            membership.ID
	MovedReports    []membership.ID
	RequestsWaiting int
	// OperatorPersonID is the platform person who deactivated when platform staff did (RequestedBy is
	// then empty): the platform's own trail of who started the handover.
	OperatorPersonID person.ID
	At               time.Time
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
	// InsertResult stores one kind's result once: stored is false when the result was already there
	// (a redelivered event) or the handover is unknown.
	InsertResult(ctx context.Context, r HandoverResult) (stored bool, err error)
}

// HandoverEventEnqueuer writes the events no aggregate carries (identity.member_handover_completed.v1)
// to the outbox, in the unit of work already open in ctx.
type HandoverEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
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
	d.Transfer = d.Transfer.joiningTx()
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
	plan := membership.HandoverPlan{ID: h.handover.NewID(), To: req.WorkTo, Target: lead, Lead: lead, Reason: HandoverReason(cmd.Reason)}
	if actor.ActsAsMemberOf(cmd.TenantID) {
		plan.RequestedBy = actor.MembershipID()
	} else {
		// platform staff (an operator in a foreign company, an impersonation session) are no member of
		// the company: the moves are stamped with the operator's person, never with the leaver
		plan.OperatorPersonID = actor.OperatorPersonID()
	}
	switch req.WorkTo {
	case membership.HandoverToMember:
		if req.WorkMemberID.IsZero() || req.WorkMemberID == leaver.ID() {
			return membership.HandoverPlan{}, ErrHandoverAssigneeNotEligible
		}
		named, err := h.w.facts.memberships.GetByID(ctx, cmd.TenantID, req.WorkMemberID)
		if errors.Is(err, membership.ErrNotFound) {
			return membership.HandoverPlan{}, ErrHandoverAssigneeNotEligible
		}
		if err != nil {
			return membership.HandoverPlan{}, err
		}
		mem, leads, tasks, err := h.worksKinds(ctx, cmd.TenantID, named, now)
		switch {
		case errors.Is(err, ErrMemberRolesInconsistent):
			return membership.HandoverPlan{}, ErrHandoverAssigneeNotEligible
		case err != nil:
			return membership.HandoverPlan{}, err
		case !mem.IsActive():
			return membership.HandoverPlan{}, ErrHandoverAssigneeNotEligible
		case !leads || !tasks:
			// the receiver must be able to work every kind of record the leaver may hold
			return membership.HandoverPlan{}, ErrHandoverAssigneeLacksPermission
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
		mem, worksLeads, worksTasks, err := h.worksKinds(ctx, tenantID, m, now)
		if err != nil {
			if errors.Is(err, ErrMemberRolesInconsistent) {
				continue
			}
			return nil, nil, err
		}
		if !mem.IsActive() {
			continue
		}
		if worksLeads {
			leads = append(leads, m.ID())
		}
		if worksTasks {
			tasks = append(tasks, m.ID())
		}
	}
	return leads, tasks, nil
}

// worksKinds says whether m holds, through a live role or an override, the permission to work
// leads (crm.leads.manage) and tasks (tasks.work_items.manage).
func (h DeactivateUserHandler) worksKinds(ctx context.Context, tenantID tenant.ID, m *membership.Membership, now time.Time) (mem authority.Member, leads, tasks bool, err error) {
	mem, roles, err := h.w.facts.project(ctx, tenantID, m, now)
	if err != nil {
		return authority.Member{}, false, false, err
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
	return mem, held[permission.IdentityPermissions.Crm.Leads.Manage], held[permission.IdentityPermissions.Tasks.WorkItems.Manage], nil
}

// joiningUnitOfWork runs fn in the transaction already in ctx when there is one, else opens its own:
// a step that takes its own unit of work can run inside a larger one.
type joiningUnitOfWork struct{ pg.UnitOfWork }

func (j joiningUnitOfWork) WithinTx(ctx context.Context, scope pg.TxScope, fn func(ctx context.Context) error) error {
	if _, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx)
	}
	return j.UnitOfWork.WithinTx(ctx, scope, fn)
}

// joiningTx is the handler whose unit of work joins the transaction of its caller.
func (h TransferReportsHandler) joiningTx() TransferReportsHandler {
	h.w.uow = joiningUnitOfWork{h.w.uow}
	return h
}

// moveReports re-parents the leaver's direct reports under the chosen manager (default the team
// lead) by the TransferReports rules. A leaver with no reports moves nothing and needs no manager.
func (h DeactivateUserHandler) moveReports(ctx context.Context, cmd DeactivateUserCommand, plan membership.HandoverPlan, reason string) (TransferReportsResult, membership.ID, error) {
	reports, err := h.w.facts.memberships.ListDirectReports(ctx, cmd.TenantID, cmd.MembershipID)
	if err != nil {
		return TransferReportsResult{}, "", fmt.Errorf("list direct reports: %w", err)
	}
	if len(reports) == 0 {
		return TransferReportsResult{}, "", nil
	}
	res, err := h.handover.Transfer.Handle(ctx, TransferReportsCommand{
		TenantID: cmd.TenantID, FromMembershipID: cmd.MembershipID, NewManagerID: cmd.Handover.ReportsToID,
		Reason: reason, Actor: cmd.Actor,
	})
	to := cmd.Handover.ReportsToID
	if to.IsZero() {
		to = plan.Lead
	}
	return res, to, err
}

// The limits of the reason a hand-over writes on every row it touches: the smallest of the columns it
// lands in, each in its own unit (identity.member_handovers and the reporting-line history: 500
// characters; the lead, reminder and task assignment histories: 1000 bytes).
const (
	handoverReasonMaxChars = MaxReasonChars
	handoverReasonMaxBytes = 1000
)

// HandoverReason is the reason every row of the handover carries, built once here and carried on the
// plan so CRM and Tasks write it as given: "Left the company: " and the deactivation reason, cut by
// whole characters to fit every column it lands in (never a byte slice, which can split a character).
func HandoverReason(reason string) string {
	return textlimit.Cut("Left the company: "+strings.TrimSpace(reason), handoverReasonMaxChars, handoverReasonMaxBytes)
}
