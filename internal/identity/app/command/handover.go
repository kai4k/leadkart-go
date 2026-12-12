package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
// work is not an active member of the company other than the leaver, or is outside the caller's
// write scope for leads or tasks (one answer for all, ADR 0076 W5). Wire: 422 assignee_not_eligible.
// Only the plan's own input is refused (ADR 0077); the deactivation writes nothing.
var ErrHandoverAssigneeNotEligible = errors.New("deactivate_user: the member to hand the work to must be active in this company, inside your scope, and not the leaver")

// ErrHandoverAssigneeLacksPermission surfaces when the member named to receive a leaver's work is
// active but cannot work every kind of record the leaver may hold (crm.leads.manage and
// tasks.work_items.manage). Wire: 422 assignee_not_eligible with a field error on the member.
var ErrHandoverAssigneeLacksPermission = errors.New("deactivate_user: the member to hand the work to lacks the permission to work leads and tasks")

// The kinds of work a handover moves and how a receiver was chosen are the one vocabulary every
// module shares (common/handover, LVR-I11).
const (
	HandoverKindLeads = handover.KindLeads
	HandoverKindTasks = handover.KindTasks
	ChosenFallback    = handover.ChosenFallback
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
	// manager; RequestsWaiting counts the permission requests that waited on the leaver, and
	// RequestsWaitingMoved those of them that went with the moved reports to their new manager (the rest
	// wait on the team lead, LVR-I8). They are what the digests of the finished handover need (ADR 0077).
	Lead                 membership.ID
	MovedReports         []membership.ID
	RequestsWaiting      int
	RequestsWaitingMoved int
	// OperatorPersonID is the platform person who deactivated when platform staff did (RequestedBy is
	// then empty): the platform's own trail of who started the handover.
	OperatorPersonID person.ID
	// Plan is the plan the event carried, kept so a retry can re-send it (LVR-I4).
	Plan membership.HandoverPlan
	At   time.Time
}

// HandoverRetry is one retry of a hand-over that needed attention (identity.member_handover_retries).
type HandoverRetry struct {
	ID         string
	HandoverID string
	TenantID   tenant.ID
	// RequestedBy is the admin who retried; OperatorPersonID the platform person when staff did.
	RequestedBy      membership.ID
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
	// (a redelivered event) or the handover is unknown. In a unit of work, the results of one handover
	// are stored one at a time until it ends (LVR-I3): a read after it sees every result stored before.
	InsertResult(ctx context.Context, r HandoverResult) (stored bool, err error)
	// InsertRetry records a retry and, in the caller's unit of work, holds the hand-over's lock (the
	// one InsertResult takes) until it ends: two retries at once re-send the plan once.
	InsertRetry(ctx context.Context, r HandoverRetry) error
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
	// Team is the reporting tree a team-scoped caller's write scope is resolved over (ADR 0076 W5);
	// a caller whose scope is the company never reads it.
	Team  TeamReader
	NewID func() string
}

// WithHandover returns the handler with the pieces a handover plan needs. A handler without them
// deactivates and ignores the plan; the composition root always wires them.
func (h MarkMemberLeftHandler) WithHandover(d HandoverDeps) MarkMemberLeftHandler {
	if d.Requests == nil || d.Store == nil || d.NewID == nil {
		panic("command: MarkMemberLeftHandler.WithHandover requests, store and id factory required")
	}
	d.Transfer = d.Transfer.joiningTx()
	h.handover = &d
	return h
}

// handoverScopes are the caller's write scopes for the two kinds of work: a receiver outside them is
// never planned, and the modules check the same reach again when the work moves (ADR 0076 W5).
type handoverScopes struct{ leads, tasks leadscope.Scope }

func (h MarkMemberLeftHandler) scopesOf(ctx context.Context, tenantID tenant.ID, actor authority.Actor, leads, tasks membership.HandoverReach) (handoverScopes, error) {
	resolve := func(r membership.HandoverReach) (leadscope.Scope, error) {
		in := leadscope.Input{MembershipID: actor.MembershipID().String(), All: r.All, Team: r.Team}
		var subtree []hierarchy.Node
		if root := in.TeamRoot(); root != "" {
			nodes, err := h.handover.Team.Subtree(ctx, tenancy.ID(tenantID.String()), root)
			if err != nil {
				return leadscope.Scope{}, err
			}
			subtree = nodes
		}
		return leadscope.Resolve(in, subtree), nil
	}
	ls, err := resolve(leads)
	if err != nil {
		return handoverScopes{}, fmt.Errorf("handover: lead scope: %w", err)
	}
	ts, err := resolve(tasks)
	if err != nil {
		return handoverScopes{}, fmt.Errorf("handover: task scope: %w", err)
	}
	return handoverScopes{leads: ls, tasks: ts}, nil
}

// receiver is what one member may take of a leaver's work: whether they are active (their person
// too), and for each kind whether they hold the permission to work it and are inside the caller's
// write scope for it.
type receiver struct {
	active                bool
	leadsPerm, tasksPerm  bool
	leadsScope, taskScope bool
}

func (r receiver) leads() bool    { return r.active && r.leadsPerm && r.leadsScope }
func (r receiver) tasks() bool    { return r.active && r.tasksPerm && r.taskScope }
func (r receiver) takesAll() bool { return r.leads() && r.tasks() }

// receiverOf judges m as a receiver. A member whose roles do not load consistently is not guessed
// about: they receive nothing.
func (h MarkMemberLeftHandler) receiverOf(ctx context.Context, tenantID tenant.ID, m *membership.Membership, s handoverScopes, now time.Time) (receiver, error) {
	mem, leads, tasks, err := h.worksKinds(ctx, tenantID, m, now)
	if errors.Is(err, ErrMemberRolesInconsistent) {
		return receiver{}, nil
	}
	if err != nil {
		return receiver{}, err
	}
	id := m.ID().String()
	return receiver{
		active: mem.IsActive(), leadsPerm: leads, tasksPerm: tasks,
		leadsScope: s.leads.MayAssignTo(id), taskScope: s.tasks.MayAssignTo(id),
	}, nil
}

// worksKinds says whether m holds, through a live role or an override (tenant.admin implying what it
// implies, [permission.Holds]), the permission to work leads (crm.leads.manage) and tasks
// (tasks.work_items.manage).
func (h MarkMemberLeftHandler) worksKinds(ctx context.Context, tenantID tenant.ID, m *membership.Membership, now time.Time) (mem authority.Member, leads, tasks bool, err error) {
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
	held := permission.Names(m.EffectivePermissions(live, now))
	p := permission.IdentityPermissions
	return mem, permission.Holds(held, p.Crm.Leads.Manage), permission.Holds(held, p.Tasks.WorkItems.Manage), nil
}

// teamLead is the leaver's team lead: the nearest active member above them, else the lowest-id
// active Company Owner. It is "" when there is nobody, which only matters when there are reports to
// move (TransferReports then refuses with manager_not_eligible) — never a reason to block the rest.
func (h MarkMemberLeftHandler) teamLead(ctx context.Context, tenantID tenant.ID, leaver *membership.Membership, now time.Time) (membership.ID, error) {
	lead, err := h.handover.Transfer.defaultManager(ctx, tenantID, leaver, now)
	if errors.Is(err, authority.ErrManagerNotEligible) {
		return "", nil
	}
	return lead, err
}

// workManager is who "the team lead" means for the work (LVR-I6): the nearest member up the leaver's
// chain who may take every kind of it (active, holds the permissions, inside the caller's write
// scope), else the lowest-id active Company Owner who may. It is "" when nobody may: the work then
// stays where it is, in the team lead's custody, and the hand-over reads needs_owner, rather than
// going to someone who cannot work it.
func (h MarkMemberLeftHandler) workManager(ctx context.Context, tenantID tenant.ID, leaver *membership.Membership, s handoverScopes, now time.Time) (membership.ID, error) {
	cur := leaver.ReportsTo()
	for range hierarchy.MaxReportingDepth {
		if cur.IsZero() || cur == leaver.ID() {
			break
		}
		up, r, err := h.chainStep(ctx, tenantID, cur, s, now)
		if errors.Is(err, membership.ErrNotFound) {
			break
		}
		if err != nil {
			return "", err
		}
		if r.takesAll() {
			return up.ID(), nil
		}
		cur = up.ReportsTo()
	}
	owners, err := h.w.facts.owners(ctx, tenantID, now)
	if err != nil {
		return "", err
	}
	ids := make([]membership.ID, 0, len(owners))
	for _, o := range owners {
		if o.IsActive() && o.ID() != leaver.ID() {
			ids = append(ids, o.ID())
		}
	}
	loaded, err := h.w.facts.memberships.GetByIDs(ctx, tenantID, ids)
	if err != nil {
		return "", fmt.Errorf("handover: load owners: %w", err)
	}
	slices.SortFunc(loaded, func(a, b *membership.Membership) int { return strings.Compare(a.ID().String(), b.ID().String()) }) // the lowest id that may
	for _, o := range loaded {
		r, err := h.receiverOf(ctx, tenantID, o, s, now)
		if err != nil {
			return "", err
		}
		if r.takesAll() {
			return o.ID(), nil
		}
	}
	return "", nil
}

// chainStep loads one manager of the leaver's chain and judges them as a receiver. A chain walk cannot
// be batched (each step's id is the previous step's manager); it is bounded by the reporting-depth cap.
func (h MarkMemberLeftHandler) chainStep(ctx context.Context, tenantID tenant.ID, id membership.ID, s handoverScopes, now time.Time) (*membership.Membership, receiver, error) {
	up, err := h.w.facts.memberships.GetByID(ctx, tenantID, id)
	if err != nil {
		return nil, receiver{}, err
	}
	r, err := h.receiverOf(ctx, tenantID, up, s, now)
	return up, r, err
}

// planInputs are the parts of a plan both the deactivation and its preview decide the same way.
type planInputs struct {
	scopes  handoverScopes
	lead    membership.ID
	manager membership.ID
}

func (h MarkMemberLeftHandler) planInputs(ctx context.Context, tenantID tenant.ID, actor authority.Actor, leaver *membership.Membership, leads, tasks membership.HandoverReach, now time.Time) (planInputs, error) {
	s, err := h.scopesOf(ctx, tenantID, actor, leads, tasks)
	if err != nil {
		return planInputs{}, err
	}
	lead, err := h.teamLead(ctx, tenantID, leaver, now)
	if err != nil {
		return planInputs{}, err
	}
	manager, err := h.workManager(ctx, tenantID, leaver, s, now)
	if err != nil {
		return planInputs{}, err
	}
	return planInputs{scopes: s, lead: lead, manager: manager}, nil
}

// resolveHandover validates the admin's choice and builds the plan the event carries. It runs after
// the deactivation policy said yes (LVR-I1) and before anything is written: a refusal writes
// nothing. The work goes to the work manager ([MarkMemberLeftHandler.workManager]), a named member
// (checked for the permissions and the caller's scope), or, for auto, to the lightest-loaded of the
// teammates who may take that kind.
func (h MarkMemberLeftHandler) resolveHandover(ctx context.Context, cmd MarkMemberLeftCommand, actor authority.Actor, leaver *membership.Membership, now time.Time) (membership.HandoverPlan, error) {
	req := *cmd.Handover
	if req.WorkTo == "" {
		req.WorkTo = membership.HandoverToManager
	}
	if !req.WorkTo.Valid() {
		return membership.HandoverPlan{}, fmt.Errorf("%w: unknown handover target %q", ErrHandoverAssigneeNotEligible, req.WorkTo)
	}
	in, err := h.planInputs(ctx, cmd.TenantID, actor, leaver, cmd.LeadReach, cmd.TaskReach, now)
	if err != nil {
		return membership.HandoverPlan{}, err
	}
	plan := membership.HandoverPlan{
		ID: h.handover.NewID(), To: req.WorkTo, Target: in.manager, Manager: in.manager, Lead: in.lead,
		Reason: handoverReason(cmd.Reason), LeadReach: cmd.LeadReach, TaskReach: cmd.TaskReach,
	}
	if actor.ActsAsMemberOf(cmd.TenantID) {
		plan.RequestedBy = actor.MembershipID()
	} else {
		// platform staff (an operator in a foreign company, an impersonation session) are no member of
		// the company: the moves are stamped with the operator's person, never with the leaver
		plan.OperatorPersonID = actor.OperatorPersonID()
	}
	switch req.WorkTo {
	case membership.HandoverToMember:
		if err := h.checkNamed(ctx, cmd.TenantID, req.WorkMemberID, leaver.ID(), in.scopes, now); err != nil {
			return membership.HandoverPlan{}, err
		}
		plan.Target = req.WorkMemberID
	case membership.HandoverToAuto:
		if plan.LeadCands, plan.TaskCands, err = h.autoCandidates(ctx, cmd.TenantID, in.lead, leaver.ID(), in.scopes, now); err != nil {
			return membership.HandoverPlan{}, err
		}
	}
	return plan, nil
}

// checkNamed refuses a named receiver who is unknown, the leaver, inactive or outside the caller's
// write scope (assignee_not_eligible, one answer for all), or who cannot work leads and tasks
// (assignee_not_eligible with lacks_permission on the field).
func (h MarkMemberLeftHandler) checkNamed(ctx context.Context, tenantID tenant.ID, id, leaver membership.ID, s handoverScopes, now time.Time) error {
	if id.IsZero() || id == leaver {
		return ErrHandoverAssigneeNotEligible
	}
	named, err := h.w.facts.memberships.GetByID(ctx, tenantID, id)
	if errors.Is(err, membership.ErrNotFound) {
		return ErrHandoverAssigneeNotEligible
	}
	if err != nil {
		return err
	}
	r, err := h.receiverOf(ctx, tenantID, named, s, now)
	switch {
	case err != nil:
		return err
	case !r.active || !r.leadsScope || !r.taskScope:
		return ErrHandoverAssigneeNotEligible
	case !r.leadsPerm || !r.tasksPerm:
		// the receiver must be able to work every kind of record the leaver may hold
		return ErrHandoverAssigneeLacksPermission
	}
	return nil
}

// autoCandidates are the leaver's teammates (the team lead's other direct reports) who may take a
// kind of work: active, holding the permission to work it, inside the caller's scope for it.
func (h MarkMemberLeftHandler) autoCandidates(ctx context.Context, tenantID tenant.ID, lead, leaver membership.ID, s handoverScopes, now time.Time) (leads, tasks []membership.ID, err error) {
	if lead.IsZero() {
		return nil, nil, nil
	}
	mates, err := h.w.facts.memberships.ListDirectReports(ctx, tenantID, lead)
	if err != nil {
		return nil, nil, fmt.Errorf("list teammates: %w", err)
	}
	for _, m := range mates {
		if m.ID() == leaver || m.Status() != membership.StatusActive {
			continue
		}
		r, err := h.receiverOf(ctx, tenantID, m, s, now)
		if err != nil {
			return nil, nil, err
		}
		if r.leads() {
			leads = append(leads, m.ID())
		}
		if r.tasks() {
			tasks = append(tasks, m.ID())
		}
	}
	return leads, tasks, nil
}

// PlanFor answers, by the deactivation's own rules and the same reads, what deactivating a member
// would decide (the dialog's preview, LVR-M1): the team lead, who "the team lead" means for the work,
// the direct reports and how many teammates auto-assign would choose from. It applies the
// deactivation's own policy first (LVR-M2): a caller who may not deactivate the member is refused
// exactly as the deactivation would refuse them. It reads only the member, their chain, their
// reports and their teammates.
func (h MarkMemberLeftHandler) PlanFor(ctx context.Context, tenantID tenant.ID, id membership.ID, actor authority.Actor, leads, tasks membership.HandoverReach) (membership.PlannedHandover, error) {
	if !actor.Valid() {
		return membership.PlannedHandover{}, authority.ErrNoAuthority
	}
	if h.handover == nil {
		return membership.PlannedHandover{}, errors.New("handover preview: the handler has no handover dependencies")
	}
	now := h.w.now()
	ctx = tenancy.WithID(ctx, tenancy.ID(tenantID.String()))
	leaver, target, err := h.w.facts.memberByID(ctx, tenantID, id, now)
	if err != nil {
		return membership.PlannedHandover{}, translateAuthorityWrite("handover_preview", err)
	}
	fresh, err := h.w.facts.freshActor(ctx, tenantID, actor, now)
	if err != nil {
		return membership.PlannedHandover{}, err
	}
	if err := h.mayDeactivate(ctx, tenantID, fresh, target, now); err != nil {
		return membership.PlannedHandover{}, err
	}
	in, err := h.planInputs(ctx, tenantID, fresh, leaver, leads, tasks, now)
	if err != nil {
		return membership.PlannedHandover{}, err
	}
	reports, err := h.w.facts.memberships.ListDirectReports(ctx, tenantID, id)
	if err != nil {
		return membership.PlannedHandover{}, fmt.Errorf("handover preview: reports: %w", err)
	}
	lc, tc, err := h.autoCandidates(ctx, tenantID, in.lead, id, in.scopes, now)
	if err != nil {
		return membership.PlannedHandover{}, err
	}
	return membership.PlannedHandover{
		TeamLead: in.lead, WorkManager: in.manager, DirectReports: len(reports),
		AutoCandidates: len(slices.Compact(slices.Sorted(slices.Values(append(lc, tc...))))),
	}, nil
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
func (h MarkMemberLeftHandler) moveReports(ctx context.Context, cmd MarkMemberLeftCommand, plan membership.HandoverPlan) (TransferReportsResult, membership.ID, error) {
	reports, err := h.w.facts.memberships.ListDirectReports(ctx, cmd.TenantID, cmd.MembershipID)
	if err != nil {
		return TransferReportsResult{}, "", fmt.Errorf("list direct reports: %w", err)
	}
	if len(reports) == 0 {
		return TransferReportsResult{}, "", nil
	}
	res, err := h.handover.Transfer.Handle(ctx, TransferReportsCommand{
		TenantID: cmd.TenantID, FromMembershipID: cmd.MembershipID, NewManagerID: cmd.Handover.ReportsToID,
		Reason: plan.Reason, Actor: cmd.Actor,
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

// handoverReason is the reason every row of the handover carries, built once here and carried on the
// plan so CRM and Tasks write it as given: "Left the company: " and the deactivation reason, cut by
// whole characters to fit every column it lands in (never a byte slice, which can split a character).
func handoverReason(reason string) string {
	return textlimit.Cut("Left the company: "+strings.TrimSpace(reason), handoverReasonMaxChars, handoverReasonMaxBytes)
}
