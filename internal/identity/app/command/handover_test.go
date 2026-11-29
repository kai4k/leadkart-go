package command_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest/permissionrequesttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

type recordingHandoverStore struct {
	rows    []command.HandoverRecord
	retries []command.HandoverRetry
}

func (s *recordingHandoverStore) InsertRetry(_ context.Context, r command.HandoverRetry) error {
	s.retries = append(s.retries, r)
	return nil
}

func (s *recordingHandoverStore) Insert(_ context.Context, h command.HandoverRecord) error {
	s.rows = append(s.rows, h)
	return nil
}

func (s *recordingHandoverStore) InsertResult(context.Context, command.HandoverResult) (bool, error) {
	return true, nil
}

// fakeTeam is the reporting tree under each listed member (themself excluded), all active.
type fakeTeam map[membership.ID][]membership.ID

func (f fakeTeam) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: id, Active: true}}
	for _, m := range f[membership.ID(id)] {
		out = append(out, hierarchy.Node{ID: m.String(), Active: true, Depth: 1})
	}
	return out, nil
}

type handoverWorld struct {
	*transferWorld
	requests *permissionrequesttest.FakeRepository
	store    *recordingHandoverStore
	h        command.DeactivateUserHandler
}

func newHandoverWorld(t *testing.T) *handoverWorld {
	t.Helper()
	w := &handoverWorld{transferWorld: newTransferWorld(t, true), requests: permissionrequesttest.NewFakeRepository(), store: &recordingHandoverStore{}}
	w.h = command.NewDeactivateUserHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, awClock).WithHandover(command.HandoverDeps{
		Requests: w.requests, Store: w.store, Transfer: w.transferWorld.h,
		NewID: func() string { return "0190a000-0000-7000-8000-0000000000d1" },
	})
	return w
}

func (w *handoverWorld) raise(t *testing.T, requester membership.ID) *permissionrequest.Request {
	t.Helper()
	r, err := permissionrequest.New("0190a000-0000-7000-8000-0000000000c1", awTenant, requester,
		permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), 7, "needed for the quarterly close", awClock())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.requests.Add(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return r
}

// companyReach is a caller whose write scope for leads and tasks is the whole company.
var companyReach = membership.HandoverReach{All: true}

func (w *handoverWorld) deactivate(t *testing.T, ho *command.HandoverRequest) error {
	t.Helper()
	return w.h.Handle(t.Context(), command.DeactivateUserCommand{
		TenantID: awTenant, MembershipID: w.leaver.ID(), Reason: "resigned", Actor: w.adminActor(t), Handover: ho,
		LeadReach: companyReach, TaskReach: companyReach,
	})
}

// worker is a role that may work leads and tasks.
func (w *handoverWorld) worker(t *testing.T) *role.Role {
	t.Helper()
	p := permission.IdentityPermissions
	return w.addRole(t, 9, "Worker", false, role.HierarchyLevelTeamLead, p.Crm.Leads.Manage, p.Tasks.WorkItems.Manage)
}

func planOf(t *testing.T, m *membership.Membership) membership.HandoverPlan {
	t.Helper()
	for _, e := range m.PullEvents() {
		if d, ok := e.(membership.DeactivatedEvent); ok {
			return d.Handover
		}
	}
	t.Fatal("no deactivation event")
	return membership.HandoverPlan{}
}

// ADR 0077: one deactivation settles, in its own transaction, what identity owns: the leaver's
// pending requests end Cancelled with their cause, their reports move under the team lead, and
// the plan is stored (the event carries it to CRM and Tasks).
func TestDeactivateUser_HandoverSettlesRequestsAndReports(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	req := w.raise(t, w.leaver.ID())

	if err := w.deactivate(t, &command.HandoverRequest{WorkTo: membership.HandoverToManager}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if w.leaver.Status() != membership.StatusInactive {
		t.Fatal("not deactivated")
	}
	got, _ := w.requests.GetByID(t.Context(), awTenant, req.ID())
	if got.State() != permissionrequest.StateCancelled || got.DecisionReason() != permissionrequest.CancelCauseRequesterLeft {
		t.Fatalf("request: %s / %q", got.State(), got.DecisionReason())
	}
	for _, r := range []*membership.Membership{w.exec1, w.exec2} {
		if m := w.managerOf(t, r); m != w.mgrM.ID() {
			t.Errorf("report %s is under %s, want the team lead %s", r.ID(), m, w.mgrM.ID())
		}
	}
	if len(w.store.rows) != 1 {
		t.Fatalf("handover rows: %d", len(w.store.rows))
	}
	row := w.store.rows[0]
	// the team lead (a Sales Manager) takes the reports; they cannot work leads, so the work goes up
	// the chain to who may: the owner, whose tenant.admin implies both permissions (LVR-I6)
	if row.WorkTo != membership.HandoverToManager || row.WorkTarget != w.ownerM.ID() || row.ReportsMoved != 2 || row.RequestsCancelled != 1 || row.ReportsTo != w.mgrM.ID() {
		t.Fatalf("row: %+v", row)
	}
	// what the digests of the finished handover will tell: the team lead and who moved
	if row.Lead != w.mgrM.ID() || len(row.MovedReports) != 2 || !slices.Contains(row.MovedReports, w.exec1.ID()) || !slices.Contains(row.MovedReports, w.exec2.ID()) {
		t.Fatalf("digest inputs: lead %s, moved %v", row.Lead, row.MovedReports)
	}
	evs := w.leaver.PullEvents()
	var plan membership.HandoverPlan
	for _, e := range evs {
		if d, ok := e.(membership.DeactivatedEvent); ok {
			plan = d.Handover
		}
	}
	if plan.ID == "" || plan.To != membership.HandoverToManager || plan.Target != w.ownerM.ID() || plan.Manager != w.ownerM.ID() || !plan.LeadReach.All || !plan.TaskReach.All {
		t.Fatalf("the event carries no plan: %+v", plan)
	}
}

// LVR-I6: "the team lead" for the work is the nearest member up the chain who may work leads and
// tasks; one who may takes it, and a chain where nobody (not even an owner) may leaves the work where
// it is (no target) instead of handing it to someone who cannot work it.
func TestDeactivateUser_HandoverManagerTargetMustWorkTheRecords(t *testing.T) {
	t.Parallel()
	t.Run("a team lead who may takes it", func(t *testing.T) {
		t.Parallel()
		w := newHandoverWorld(t)
		lead := w.memberReporting(t, w.mgrM.ID(), w.worker(t))
		leaver := w.memberReporting(t, lead.ID(), w.exec)
		if err := w.h.Handle(t.Context(), command.DeactivateUserCommand{TenantID: awTenant, MembershipID: leaver.ID(), Reason: "resigned", Actor: w.adminActor(t),
			Handover: &command.HandoverRequest{}, LeadReach: companyReach, TaskReach: companyReach}); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		if p := planOf(t, leaver); p.Target != lead.ID() || p.Lead != lead.ID() {
			t.Fatalf("plan: target %s lead %s, want %s", p.Target, p.Lead, lead.ID())
		}
	})
	t.Run("a chain where nobody may leaves the work where it is", func(t *testing.T) {
		t.Parallel()
		w := newHandoverWorld(t)
		// the caller's scope reaches only themself: nobody up the chain is inside it
		if err := w.h.Handle(t.Context(), command.DeactivateUserCommand{TenantID: awTenant, MembershipID: w.leaver.ID(), Reason: "resigned", Actor: w.adminActor(t),
			Handover: &command.HandoverRequest{}}); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		if p := planOf(t, w.leaver); p.ID == "" || !p.Target.IsZero() || !p.Manager.IsZero() || p.Lead != w.mgrM.ID() {
			t.Fatalf("plan: %+v, want no work target and the team lead kept for the reports", p)
		}
		if w.store.rows[0].ReportsMoved != 2 {
			t.Fatalf("the reports still move under the team lead: %+v", w.store.rows[0])
		}
	})
}

// LVR-I1: the deactivation policy decides before any plan is resolved. The company's only owner, who
// has nobody above them and no other owner, is the last owner (409), not a missing manager (422); and a
// caller without rank over the leaver is refused by rank, whatever the plan names.
func TestDeactivateUser_HandoverPolicyDecidesBeforeThePlan(t *testing.T) {
	t.Parallel()
	solo := newHandoverWorld(t)
	err := solo.h.Handle(t.Context(), command.DeactivateUserCommand{TenantID: awTenant, MembershipID: solo.ownerM.ID(), Reason: "resigned", Actor: superActor(t),
		Handover: &command.HandoverRequest{}, LeadReach: companyReach, TaskReach: companyReach})
	if !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("the sole owner: err = %v, want last_owner_protected, never manager_not_eligible", err)
	}
	if solo.ownerM.Status() != membership.StatusActive || len(solo.store.rows) != 0 {
		t.Fatal("a refused deactivation wrote something")
	}
	junior := actorAs(t, solo.exec1.ID(), authority.RankUser)
	err = solo.h.Handle(t.Context(), command.DeactivateUserCommand{TenantID: awTenant, MembershipID: solo.leaver.ID(), Reason: "resigned", Actor: junior,
		Handover: &command.HandoverRequest{WorkTo: membership.HandoverToMember, WorkMemberID: "0190a000-0000-7000-8000-0000000000ff"}})
	if errors.Is(err, command.ErrHandoverAssigneeNotEligible) || err == nil {
		t.Fatalf("a caller without rank: err = %v, want the rank refusal before the plan's", err)
	}
}

// LVR-M1, LVR-M2: the preview is the deactivation's own planner. It answers what the deactivation
// would decide (the team lead, who takes the work, the candidates) and refuses a caller the
// deactivation would refuse.
func TestHandoverPreview_IsTheDeactivationsOwnPlan(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	mate := w.memberReporting(t, w.mgrM.ID(), w.worker(t))
	got, err := w.h.PlanFor(t.Context(), awTenant, w.leaver.ID(), w.adminActor(t), companyReach, companyReach)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if got.TeamLead != w.mgrM.ID() || got.WorkManager != w.ownerM.ID() || got.DirectReports != 2 || got.AutoCandidates != 1 {
		t.Fatalf("preview %+v; want lead %s, work to the owner, 2 reports, 1 candidate (%s)", got, w.mgrM.ID(), mate.ID())
	}
	if _, err := w.h.PlanFor(t.Context(), awTenant, w.leaver.ID(), actorAs(t, w.exec1.ID(), authority.RankUser), companyReach, companyReach); err == nil {
		t.Fatal("a caller without rank over the member was answered a preview")
	}
	if w.leaver.Status() != membership.StatusActive || len(w.store.rows) != 0 {
		t.Fatal("a preview wrote something")
	}
}

// LVR-I9: writes follow the caller's write scope (ADR 0076 W5). A team-scoped caller cannot name a
// receiver outside their own subtree, nor see one planned for them.
func TestDeactivateUser_HandoverReceiverMustBeInsideTheCallersScope(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	team := membership.HandoverReach{Team: true}
	outside := w.memberReporting(t, w.ownerM.ID(), w.worker(t)) // works both, but under the owner, not the caller
	caller := w.adminActor(t)
	w.h = w.h.WithHandover(command.HandoverDeps{
		Requests: w.requests, Store: w.store, Transfer: w.transferWorld.h, Team: fakeTeam{caller.MembershipID(): {w.leaver.ID(), w.exec1.ID()}},
		NewID: func() string { return "0190a000-0000-7000-8000-0000000000d2" },
	})
	err := w.h.Handle(t.Context(), command.DeactivateUserCommand{TenantID: awTenant, MembershipID: w.leaver.ID(), Reason: "resigned", Actor: caller,
		Handover: &command.HandoverRequest{WorkTo: membership.HandoverToMember, WorkMemberID: outside.ID()}, LeadReach: team, TaskReach: team})
	if !errors.Is(err, command.ErrHandoverAssigneeNotEligible) {
		t.Fatalf("a receiver outside the caller's team: err = %v", err)
	}
	if w.leaver.Status() != membership.StatusActive || len(w.store.rows) != 0 {
		t.Fatal("a refused plan wrote something")
	}
}

// ADR 0077: platform staff are no member of the company, so a deactivation they make carries the
// operator's person and no member: the plan names no admin, and the moves are never stamped with
// the leaver.
func TestDeactivateUser_HandoverByPlatformStaffNamesTheOperatorNotAMember(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	r := authority.RankOwner.Int()
	op := person.ID(awID(8123))
	staff, err := authority.NewActor(authority.ActorInput{MembershipID: membership.ID(awID(9999)), TenantID: "44444444-4444-4444-4444-444444444444",
		Rank: &r, IsSuperUser: true, MayManageRoles: true, OperatorPersonID: op})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	if err := w.h.Handle(t.Context(), command.DeactivateUserCommand{
		TenantID: awTenant, MembershipID: w.leaver.ID(), Reason: "resigned", Actor: staff, Handover: &command.HandoverRequest{WorkTo: membership.HandoverToManager},
	}); err != nil {
		t.Fatalf("deactivate as staff: %v", err)
	}
	var plan membership.HandoverPlan
	for _, e := range w.leaver.PullEvents() {
		if d, ok := e.(membership.DeactivatedEvent); ok {
			plan = d.Handover
		}
	}
	if !plan.RequestedBy.IsZero() || plan.OperatorPersonID != op {
		t.Fatalf("plan: requested by %q, operator %q; want no member and %q", plan.RequestedBy, plan.OperatorPersonID, op)
	}
	if row := w.store.rows[0]; !row.RequestedBy.IsZero() || row.OperatorPersonID != op {
		t.Fatalf("row: %+v", row)
	}
}

// A named receiver who is not an active member is refused before anything is written.
func TestDeactivateUser_HandoverRefusesAnIneligibleReceiver(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	req := w.raise(t, w.leaver.ID())
	for name, to := range map[string]membership.ID{"the leaver": w.leaver.ID(), "nobody": "0190a000-0000-7000-8000-0000000000ff"} {
		err := w.deactivate(t, &command.HandoverRequest{WorkTo: membership.HandoverToMember, WorkMemberID: to})
		if !errors.Is(err, command.ErrHandoverAssigneeNotEligible) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	got, _ := w.requests.GetByID(t.Context(), awTenant, req.ID())
	if w.leaver.Status() != membership.StatusActive || got.State() != permissionrequest.StatePending || len(w.store.rows) != 0 {
		t.Fatal("a refused plan wrote something")
	}
}

// A named member gets the work; reports go to the manager the admin names.
func TestDeactivateUser_HandoverToANamedMember(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	p := permission.IdentityPermissions
	worker := w.addRole(t, 9, "Worker", false, role.HierarchyLevelTeamLead, p.Crm.Leads.Manage, p.Tasks.WorkItems.Manage)
	named := w.memberReporting(t, w.mgrM.ID(), worker)
	if err := w.deactivate(t, &command.HandoverRequest{WorkTo: membership.HandoverToMember, WorkMemberID: named.ID(), ReportsToID: w.tl2.ID()}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	row := w.store.rows[0]
	if row.WorkTarget != named.ID() || row.ReportsTo != w.tl2.ID() {
		t.Fatalf("row: %+v", row)
	}
	if m := w.managerOf(t, w.exec1); m != w.tl2.ID() {
		t.Errorf("report under %s, want %s", m, w.tl2.ID())
	}
}

// A named member who cannot work leads and tasks is refused before anything is written.
func TestDeactivateUser_HandoverRefusesAMemberWhoCannotWorkTheRecords(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	err := w.deactivate(t, &command.HandoverRequest{WorkTo: membership.HandoverToMember, WorkMemberID: w.tl2.ID()}) // a team lead holds neither manage permission
	if !errors.Is(err, command.ErrHandoverAssigneeLacksPermission) {
		t.Fatalf("err = %v", err)
	}
	if w.leaver.Status() != membership.StatusActive || len(w.store.rows) != 0 {
		t.Fatal("a refused plan wrote something")
	}
}

// Auto lists, per kind, the teammates (the team lead's other reports) who hold the permission.
func TestDeactivateUser_HandoverAutoNamesTheCandidatesPerKind(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	p := permission.IdentityPermissions
	leadsOnly := w.addRole(t, 9, "Leads only", false, role.HierarchyLevelTeamLead, p.Crm.Leads.Manage)
	both := w.addRole(t, 10, "Both", false, role.HierarchyLevelTeamLead, p.Crm.Leads.Manage, p.Tasks.WorkItems.Manage)
	a, b := w.memberReporting(t, w.mgrM.ID(), leadsOnly), w.memberReporting(t, w.mgrM.ID(), both)
	if err := w.deactivate(t, &command.HandoverRequest{WorkTo: membership.HandoverToAuto}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	var plan membership.HandoverPlan
	for _, e := range w.leaver.PullEvents() {
		if d, ok := e.(membership.DeactivatedEvent); ok {
			plan = d.Handover
		}
	}
	if len(plan.LeadCands) != 2 || len(plan.TaskCands) != 1 || plan.TaskCands[0] != b.ID() {
		t.Fatalf("candidates: leads %v tasks %v (a=%s b=%s)", plan.LeadCands, plan.TaskCands, a.ID(), b.ID())
	}
}

// LVR-I2: the hand-over reason is built once, cut by whole characters to the smallest column it lands
// in (500 characters, 1000 bytes), and rides the plan: a multi-byte character at the limit is dropped,
// never split into invalid UTF-8.
func TestHandoverReason_IsCutByWholeCharactersToEveryColumn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reason          string
		maxChars, bytes int
	}{
		"curly apostrophes past the byte limit": {strings.Repeat("’", 500), 345, 999},
		"Latin text past the character limit":   {strings.Repeat("a", 500), 500, 500},
		"an apostrophe straddling byte 500":     {strings.Repeat("a", 463) + "’" + strings.Repeat("b", 20), 500, 502},
	} {
		got := command.HandoverReason(c.reason)
		if !utf8.ValidString(got) || !strings.HasPrefix(got, "Left the company: ") {
			t.Errorf("%s: invalid or unprefixed", name)
		}
		if n := utf8.RuneCountInString(got); n > 500 || len(got) > 1000 || n != c.maxChars || len(got) != c.bytes {
			t.Errorf("%s: %d characters, %d bytes; want %d, %d", name, n, len(got), c.maxChars, c.bytes)
		}
	}
	w := newHandoverWorld(t)
	if err := w.h.Handle(t.Context(), command.DeactivateUserCommand{
		TenantID: awTenant, MembershipID: w.leaver.ID(), Reason: strings.Repeat("’", 500), Actor: w.adminActor(t),
		Handover: &command.HandoverRequest{WorkTo: membership.HandoverToManager},
	}); err != nil {
		t.Fatalf("deactivate with a 1500-byte reason: %v", err)
	}
	if got := w.store.rows[0].Reason; got != command.HandoverReason(strings.Repeat("’", 500)) {
		t.Fatalf("row reason is not the plan's reason")
	}
	for _, e := range w.leaver.PullEvents() {
		if d, ok := e.(membership.DeactivatedEvent); ok && d.Handover.Reason != w.store.rows[0].Reason {
			t.Fatalf("the plan carries %q", d.Handover.Reason)
		}
	}
}

// LVR-I8: the requests that waited on the leaver are split by where their requester went: those of the
// reports that moved now wait on the reports' new manager, those of a report that could not move (not
// junior to the new manager) on the team lead. The row keeps both counts for the digests.
func TestDeactivateUser_HandoverSplitsTheWaitingRequestsByWhereTheReportWent(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	peer := w.memberReporting(t, w.leaver.ID(), w.teamLead) // as senior as the new manager: stays
	w.requests.ManagerLookup(func(id membership.ID) membership.ID {
		m, err := w.members.GetByID(t.Context(), awTenant, id)
		if err != nil {
			return ""
		}
		return m.ReportsTo()
	})
	for i, who := range []membership.ID{w.exec1.ID(), peer.ID()} {
		r, err := permissionrequest.New(permissionrequest.ID(awID(7100+i)), awTenant, who,
			permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), 7, "needed for the quarterly close", awClock())
		if err != nil {
			t.Fatal(err)
		}
		if err := w.requests.Add(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.deactivate(t, &command.HandoverRequest{ReportsToID: w.tl2.ID()}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	row := w.store.rows[0]
	if row.ReportsSkipped != 1 || row.RequestsWaiting != 2 || row.RequestsWaitingMoved != 1 {
		t.Fatalf("row: skipped %d, waiting %d, moved %d; want 1, 2, 1", row.ReportsSkipped, row.RequestsWaiting, row.RequestsWaitingMoved)
	}
}

// Without a plan the deactivation is exactly what it was: nothing else is written.
func TestDeactivateUser_WithoutAPlanWritesNoHandover(t *testing.T) {
	t.Parallel()
	w := newHandoverWorld(t)
	if err := w.deactivate(t, nil); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if len(w.store.rows) != 0 || w.managerOf(t, w.exec1) != w.leaver.ID() {
		t.Fatal("a deactivation without a plan moved something")
	}
}
