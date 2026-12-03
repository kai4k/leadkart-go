package query_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

type fakeReminders struct {
	mu     sync.Mutex
	agenda homefacts.Agenda
	calls  int
	gotWho string
	gotEnd time.Time
}

func (f *fakeReminders) Agenda(_ context.Context, _ tenancy.ID, membershipID string, _, dayEnd, _ time.Time, _ int) (homefacts.Agenda, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.gotWho, f.gotEnd = membershipID, dayEnd
	return f.agenda, nil
}

type fakeIdentity struct {
	mu      sync.Mutex
	names   map[string]homefacts.MemberName
	members int64
	calls   int
	asked   []string
}

// fakeQueue is the caller's approver queue (bound by the port in production).
type fakeQueue struct {
	mu        sync.Mutex
	decides   bool
	approvals homefacts.Approvals
	calls     int
}

func (f *fakeQueue) Decides() bool { return f.decides }

func (f *fakeQueue) Decidable(context.Context, tenancy.ID, int) (homefacts.Approvals, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.approvals, nil
}

func (f *fakeIdentity) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]homefacts.MemberName, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.asked = ids
	return f.names, nil
}

func (f *fakeIdentity) ActiveMembers(context.Context, tenancy.ID) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.members, nil
}

// askAs asks the Home as a given member (the reminders are the caller's own).
func askAs(t *testing.T, f deps, kind query.Kind, perms ...string) query.Summary {
	t.Helper()
	f.o = cmpOr(f.o, &fakeOrders{offset: 330})
	q := query.Query{TenantID: tenantID, MembershipID: "mem-1", Kind: kind, Has: has(perms...), Scope: leadscope.All(), Tier: "all"}
	if f.q != nil {
		q.Approvals = f.q
	}
	s, err := handlerFull(f).Handle(t.Context(), q)
	require.NoError(t, err)
	return s
}

func cmpOr[T any](v, def *T) *T {
	if v == nil {
		return def
	}
	return v
}

func TestFollowUps_AreTheCallersOwnReminders_DueByTheEndOfToday(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)
	r := &fakeReminders{agenda: homefacts.Agenda{DueToday: 5, Rows: []homefacts.Reminder{
		{ID: "r1", LeadID: "l1", LeadName: "Dr. Mehta Clinic", Stage: "interested", Temperature: "hot", DueAt: due},
	}}}
	s := askAs(t, deps{r: r}, query.KindRep, "crm.leads.read")
	require.Equal(t, &query.FollowUps{Count: 5, Items: []query.FollowUpItem{
		{ID: "r1", Name: "Dr. Mehta Clinic", At: "2026-11-24T11:30:00+05:30", Stage: "interested", Temperature: "hot"},
	}}, s.Widgets.FollowUps)
	require.Equal(t, "mem-1", r.gotWho, "the caller's own reminders")
	require.Equal(t, time.Date(2026, 11, 24, 18, 30, 0, 0, time.UTC), r.gotEnd, "the end of the company's business day")
	require.Nil(t, askAs(t, deps{r: r}, query.KindRep).Widgets.FollowUps, "no leads permission, absent")
}

func TestNextVisit_IsTheNextReminderToday_AbsentWhenNothingIsLeft(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)
	r := &fakeReminders{agenda: homefacts.Agenda{Next: &homefacts.Reminder{
		ID: "r1", LeadID: "l1", LeadName: "Dr. Mehta Clinic", Area: "Aundh", City: "Pune", Note: "Offer the 10+1 scheme", DueAt: at,
	}}}
	s := askAs(t, deps{r: r}, query.KindRep, "crm.leads.read")
	require.Equal(t, &query.NextVisit{
		ID: "r1", Name: "Dr. Mehta Clinic", Area: "Aundh", City: "Pune", At: "2026-11-24T11:30:00+05:30", Note: "Offer the 10+1 scheme", LeadID: "l1",
	}, s.Widgets.NextVisit)

	s = askAs(t, deps{r: &fakeReminders{}}, query.KindRep, "crm.leads.read")
	require.Nil(t, s.Widgets.NextVisit, "nothing left today: the key is absent")
	require.NotNil(t, s.Widgets.FollowUps)
}

// Review RG1-I2: the approvals are the caller's approver queue, exactly: present when that
// queue lets the caller decide anything, absent otherwise, whatever permission they hold.
func TestApprovals_AreTheCallersApproverQueue_NotAPermission(t *testing.T) {
	t.Parallel()
	asked := time.Date(2026, 11, 23, 12, 35, 0, 0, time.UTC)
	q := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 2, Oldest: []homefacts.PendingRequest{
		{ID: "q1", RequesterName: "Amit Deshmukh", CreatedAt: asked}, {ID: "q2", RequesterName: "Priya Nair", CreatedAt: asked.Add(time.Hour)},
	}}}
	s := askAs(t, deps{q: q}, query.KindOwner)
	require.Equal(t, &query.Approvals{Count: 2, OldestAt: "2026-11-23T18:05:00+05:30", Items: []query.ApprovalItem{
		{ID: "q1", Kind: "permission", RequesterName: "Amit Deshmukh"}, {ID: "q2", Kind: "permission", RequesterName: "Priya Nair"},
	}}, s.Widgets.Approvals, "the queue decides, not identity.roles.approve")

	nope := &fakeQueue{approvals: q.approvals}
	s = askAs(t, deps{q: nope}, query.KindOwner, "identity.roles.approve")
	require.Nil(t, s.Widgets.Approvals, "a caller the queue lets decide nothing has no approvals, the permission notwithstanding")
	require.Nil(t, s.Widgets.Today, "and no permission-requests row")
	require.Zero(t, nope.calls, "and the queue is never read")
	require.Nil(t, askAs(t, deps{}, query.KindOwner, "identity.roles.approve").Widgets.Approvals, "no queue bound: absent")

	// Review FG-I1: the queue reads a bounded window; beyond it the count is a floor and says so.
	capped := askAs(t, deps{q: &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 100, CountCapped: true}}}, query.KindOwner)
	require.True(t, capped.Widgets.Approvals.CountCapped)
	require.EqualValues(t, 100, capped.Widgets.Approvals.Count)
	require.False(t, askAs(t, deps{q: q}, query.KindOwner).Widgets.Approvals.CountCapped, "an exact count carries no flag")

	empty := askAs(t, deps{q: &fakeQueue{decides: true}}, query.KindOwner)
	require.Equal(t, &query.Approvals{Items: []query.ApprovalItem{}}, empty.Widgets.Approvals, "nothing waiting: an empty list, no oldest")
}

// Approvals design 2026-11-29: the reserved kinds go live. A discount override carries its discount
// and the requester's limit in percent with the quotation number; a write-off its amount and the
// order number.
func TestApprovals_WordTheDiscountAndWriteOffKinds(t *testing.T) {
	t.Parallel()
	asked := time.Date(2026, 11, 23, 12, 35, 0, 0, time.UTC)
	q := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 2, Oldest: []homefacts.PendingRequest{
		{ID: "d1", Kind: homefacts.ApprovalKindDiscountOverride, RequesterName: "Amit", CreatedAt: asked, Ref: "QT-0935", DetailBps: 850, LimitBps: 500},
		{ID: "w1", Kind: homefacts.ApprovalKindWriteOff, RequesterName: "Neha", CreatedAt: asked.Add(time.Hour), Ref: "SO-1042", AmountPaise: 45000},
	}}}
	s := askAs(t, deps{q: q}, query.KindOwner)
	require.Equal(t, []query.ApprovalItem{
		{ID: "d1", Kind: "discount_override", RequesterName: "Amit", Ref: "QT-0935", DetailPct: new(8.5), LimitPct: new(5.0)},
		{ID: "w1", Kind: "write_off", RequesterName: "Neha", Ref: "SO-1042", AmountPaise: new(int64(45000))},
	}, s.Widgets.Approvals.Items)
}

// ADR 0078, review ACR-I4: a sign-in email-change request the caller may decide joins the
// queue as kind email_change, named by its requester, with nothing else to show.
func TestApprovals_WordTheEmailChangeKind(t *testing.T) {
	t.Parallel()
	asked := time.Date(2026, 12, 3, 12, 35, 0, 0, time.UTC)
	q := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 1, Oldest: []homefacts.PendingRequest{
		{ID: "e1", Kind: homefacts.ApprovalKindEmailChange, RequesterName: "Ravi", CreatedAt: asked},
	}}}
	s := askAs(t, deps{q: q}, query.KindOwner)
	require.Equal(t, []query.ApprovalItem{{ID: "e1", Kind: "email_change", RequesterName: "Ravi"}}, s.Widgets.Approvals.Items)
}

func TestTeamPerformance_IsWhatEachMemberSold_NamedInOneCall_WithoutTargets(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, sellers: []homefacts.SellerSale{{MembershipID: "m1", SoldPaise: 69000000}, {MembershipID: "m2", SoldPaise: 100}, {MembershipID: "m3", SoldPaise: 5}}}
	i := &fakeIdentity{names: map[string]homefacts.MemberName{"m1": {PersonID: "p1", Name: "Priya Nair"}, "m2": {PersonID: "p2", Name: "Amit Deshmukh"}}}
	// Review RG1-I1: the numbers are orders data, the names identity's: both permissions.
	require.Nil(t, askAs(t, deps{o: o, id: i}, query.KindOwner, "identity.users.view").Widgets.TeamPerformance, "no orders permission, absent")
	require.Nil(t, askAs(t, deps{o: o, id: i}, query.KindOwner, "orders.orders.read").Widgets.TeamPerformance, "no users permission, absent")
	s := askAs(t, deps{o: o, id: i}, query.KindOwner, "identity.users.view", "orders.orders.read")
	require.Equal(t, &query.TeamPerformance{Period: "2026-11", Items: []query.TeamMember{
		{PersonID: "p1", Name: "Priya Nair", SoldPaise: 69000000}, {PersonID: "p2", Name: "Amit Deshmukh", SoldPaise: 100},
	}}, s.Widgets.TeamPerformance, "a seller with no resolvable name is left out")
	require.Equal(t, []string{"m1", "m2", "m3"}, i.asked)
	require.NotContains(t, string(mustJSON(t, s.Widgets.TeamPerformance)), "target", "Go stores no targets: the key is never sent")
}
