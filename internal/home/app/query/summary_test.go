package query_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// ----- fakes (one per facts interface, recording what the handler asked) -----

type fakeOrders struct {
	mu          sync.Mutex // the handler reads the widgets concurrently
	offset      int
	terms       int
	basis       string
	counts      []homefacts.StateCount
	queues      map[string]homefacts.WaitingOrders
	recent      []homefacts.OrderRow
	recv        homefacts.Receivables
	collected   []homefacts.DayAmount
	payments    []homefacts.PaymentRow
	customers   map[string]homefacts.OrderRow
	topProducts []homefacts.ProductSale
	sellers     []homefacts.SellerSale
	goals       map[string]int64
	memberSales map[string]int64
	byDay       []homefacts.DayIndexAmount
	gotMembers  []homefacts.MemberRestriction
	gotSales    []homefacts.MemberRestriction
	gotBases    []string
	cheques     homefacts.Cheques
	err         error
	gotR        []homefacts.LeadRestriction
	gotFrom     time.Time
	gotTo       time.Time
	gotCutoff   time.Time
	gotStates   []string
	gotAsOf     time.Time
	gotRows     int
	calls       atomic.Int32
}

func (f *fakeOrders) touch(r homefacts.LeadRestriction) func() {
	f.calls.Add(1)
	f.mu.Lock()
	f.gotR = append(f.gotR, r)
	return f.mu.Unlock
}

func (f *fakeOrders) Policy(context.Context, tenancy.ID) (homefacts.BusinessPolicy, error) {
	return homefacts.BusinessPolicy{OffsetMinutes: f.offset, CreditTermsDays: f.terms, Basis: cmp.Or(f.basis, "billed")}, nil
}
func (f *fakeOrders) StateCounts(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, from, to time.Time) ([]homefacts.StateCount, error) {
	defer f.touch(r)()
	f.gotFrom, f.gotTo = from, to
	return f.counts, f.err
}
func (f *fakeOrders) Queues(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, cutoff time.Time, states []string, perState int) (map[string]homefacts.WaitingOrders, error) {
	defer f.touch(r)()
	f.gotCutoff, f.gotStates, f.gotRows = cutoff, states, perState
	return f.queues, f.err
}
func (f *fakeOrders) Recent(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _ int) ([]homefacts.OrderRow, error) {
	defer f.touch(r)()
	return f.recent, f.err
}
func (f *fakeOrders) Receivables(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, asOf time.Time, _ int) (homefacts.Receivables, error) {
	defer f.touch(r)()
	f.gotAsOf = asOf
	return f.recv, f.err
}
func (f *fakeOrders) Cheques(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _ time.Time) (homefacts.Cheques, error) {
	defer f.touch(r)()
	return f.cheques, f.err
}
func (f *fakeOrders) CollectedByDay(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, from, to time.Time, _ int) ([]homefacts.DayAmount, error) {
	defer f.touch(r)()
	f.gotFrom, f.gotTo = from, to
	return f.collected, f.err
}
func (f *fakeOrders) RecentPayments(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _ int) ([]homefacts.PaymentRow, error) {
	defer f.touch(r)()
	return f.payments, f.err
}
func (f *fakeOrders) TopProducts(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _ string, _, _ time.Time, _ int) ([]homefacts.ProductSale, error) {
	defer f.touch(r)()
	return f.topProducts, f.err
}
func (f *fakeOrders) Customers(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _ []string) (map[string]homefacts.OrderRow, error) {
	defer f.touch(r)()
	return f.customers, f.err
}
func (f *fakeOrders) SalesBySeller(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _ string, _, _ time.Time, _ int) ([]homefacts.SellerSale, error) {
	defer f.touch(r)()
	return f.sellers, f.err
}

func (f *fakeOrders) Goals(_ context.Context, _ tenancy.ID, _ string, m homefacts.MemberRestriction) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls.Add(1)
	f.gotMembers = append(f.gotMembers, m)
	return f.goals, f.err
}
func (f *fakeOrders) MemberSales(_ context.Context, _ tenancy.ID, m homefacts.MemberRestriction, basis string, _, _ time.Time) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls.Add(1)
	f.gotSales = append(f.gotSales, m)
	f.gotBases = append(f.gotBases, basis)
	return f.memberSales, f.err
}
func (f *fakeOrders) SalesByDay(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, basis string, _, _ time.Time) ([]homefacts.DayIndexAmount, error) {
	defer f.touch(r)()
	f.gotBases = append(f.gotBases, basis)
	return f.byDay, f.err
}

// fakeTargets counts the members still to set: toSet for any reach that covers someone.
type fakeTargets struct {
	toSet  int64
	asked  []string
	reach  []leadscope.Reach
	called atomic.Int32
}

func (f *fakeTargets) ToSet(_ context.Context, _ tenancy.ID, reach leadscope.Reach, period string) (int64, error) {
	f.called.Add(1)
	f.asked = append(f.asked, period)
	f.reach = append(f.reach, reach)
	if !reach.Any() {
		return 0, nil
	}
	return f.toSet, nil
}

// leadNames is the contact a test Home names its rows with.
type leadNames = map[string]leadcontact.Contact

type fakeLeads struct {
	mu    sync.Mutex // parallel subtests may share one fake
	names map[string]leadcontact.Contact
	calls atomic.Int32
	asked []string
}

func (f *fakeLeads) Contacts(_ context.Context, _ tenancy.ID, ids []string) (map[string]leadcontact.Contact, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = ids
	return f.names, nil
}

type fakeCompanies struct{}

func (fakeCompanies) Name(context.Context, tenancy.ID) (string, error) { return "Shree Lifecare", nil }

// fakeAssigned answers the leads the scope's members hold.
type fakeAssigned struct {
	ids   []string
	calls atomic.Int32
}

func (f *fakeAssigned) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	f.calls.Add(1)
	return f.ids, nil
}
func (f *fakeAssigned) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	return "", false, errors.New("not used")
}

var now = time.Date(2026, 11, 24, 5, 12, 0, 0, time.UTC) // 10:42 at +05:30

func has(perms ...string) func(string) bool {
	return func(p string) bool {
		for _, h := range perms {
			if h == p {
				return true
			}
		}
		return false
	}
}

func handler(o *fakeOrders, l *fakeLeads, a *fakeAssigned) query.SummaryHandler {
	return handlerWith(o, l, a, &fakeDispatch{}, &fakeInventory{})
}

func handlerWith(o *fakeOrders, l *fakeLeads, a *fakeAssigned, d *fakeDispatch, i *fakeInventory) query.SummaryHandler {
	return query.NewSummaryHandler(query.Deps{
		Orders: o, Leads: l, Companies: fakeCompanies{}, Assigned: a, Dispatch: d, Inventory: i,
		Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Targets: &fakeTargets{}, Now: func() time.Time { return now },
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

const tenantID tenancy.ID = "11111111-1111-1111-1111-111111111111"

func TestParseKind(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"owner", "office", "rep", "accounts"} {
		got, err := query.ParseKind(k)
		require.NoError(t, err)
		require.Equal(t, query.Kind(k), got)
	}
	for _, bad := range []string{"", "Owner", "admin", "owner "} {
		_, err := query.ParseKind(bad)
		require.ErrorIs(t, err, query.ErrInvalidKind)
	}
}

func TestOwnerHome_OrdersMonth_IsGroupedInLifecycleOrder_WithoutCancelled(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330,
		counts: []homefacts.StateCount{{State: "complete", Count: 46}, {State: "cancelled", Count: 9}, {State: "confirmed", Count: 7}, {State: "quotation_approved", Count: 18}, {State: "packed", Count: 11}, {State: "invoiced", Count: 5}},
		queues: map[string]homefacts.WaitingOrders{"packed": {Total: 11, OverCutoff: 3}},
	}
	s, err := handler(o, &fakeLeads{}, &fakeAssigned{}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindOwner, Has: has("orders.orders.read_all"), Scope: leadscope.All(), Tier: "all",
	})
	require.NoError(t, err)
	require.Equal(t, "Shree Lifecare", s.CompanyName)
	require.Equal(t, "all", s.Scope)
	require.Equal(t, "2026-11-24T10:42:00+05:30", s.AsOf.Format(time.RFC3339), "the company's own offset")

	m := s.Widgets.OrdersMonth
	require.NotNil(t, m)
	require.Equal(t, "2026-11", m.Period)
	require.EqualValues(t, 87, m.Total, "cancelled is left out")
	require.EqualValues(t, 41, m.Open, "everything not complete")
	require.EqualValues(t, 3, m.WaitingOver24hForInvoice)
	var order []string
	for _, c := range m.ByState {
		order = append(order, c.State)
	}
	require.Equal(t, []string{"quotation_approved", "confirmed", "packed", "invoiced", "complete"}, order)

	// The month is the company's: [Nov 1 00:00 +05:30, Dec 1 00:00 +05:30) in UTC.
	require.Equal(t, time.Date(2026, 10, 31, 18, 30, 0, 0, time.UTC), o.gotFrom)
	require.Equal(t, time.Date(2026, 11, 30, 18, 30, 0, 0, time.UTC), o.gotTo)
	require.Equal(t, now.Add(-24*time.Hour), o.gotCutoff)
	require.Nil(t, s.Widgets.MyOrders, "another Home's widget is absent")
	require.Nil(t, s.Widgets.InvoicesToRaise)
}

func TestAWidgetTheCallerMayNotSeeIsAbsent_AndItsFactsAreNeverRead(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]query.Kind{"owner": query.KindOwner, "rep": query.KindRep, "accounts": query.KindAccounts} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, l := &fakeOrders{}, &fakeLeads{}
			s, err := handler(o, l, &fakeAssigned{}).Handle(t.Context(), query.Query{TenantID: tenantID, Kind: kind, Has: has(), Scope: leadscope.All(), Tier: "all"})
			require.NoError(t, err)
			require.Equal(t, query.Widgets{}, s.Widgets)
			require.Zero(t, o.calls.Load(), "no permission, no read")
		})
	}
}

func TestScopeIsResolvedOnce_AndEveryWidgetReadsInsideIt(t *testing.T) {
	t.Parallel()
	team, err := leadscope.Resolve(t.Context(), nil, tenantID, leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"})
	require.NoError(t, err)
	o := &fakeOrders{recent: []homefacts.OrderRow{{ID: "o1", Number: "SO-0007", CustomerLeadID: "l1", State: "packing", TotalPaise: 1290000}}}
	l := &fakeLeads{names: leadNames{"l1": {Name: "Dr. Kulkarni Clinic", City: "Pune"}}}
	a := &fakeAssigned{ids: []string{"l1", "l2"}}
	s, err := handler(o, l, a).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindRep, Has: has("orders.orders.read"), Scope: team, Tier: "own",
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, a.calls.Load(), "the lead ids are read once per request")
	require.Equal(t, []homefacts.LeadRestriction{{Restricted: true, LeadIDs: []string{"l1", "l2"}}}, o.gotR)
	require.Equal(t, "own", s.Scope)
	require.Equal(t, []query.OrderLine{{ID: "o1", Ref: "SO-0007", Name: "Dr. Kulkarni Clinic", TotalPaise: 1290000, State: "packing"}}, s.Widgets.MyOrders.Items)
}

func TestTheZeroScopeSeesNothing_NotEverything(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{}
	_, err := handler(o, &fakeLeads{}, &fakeAssigned{ids: []string{"leak"}}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindRep, Has: has("orders.orders.read"), Scope: leadscope.Scope{}, Tier: "own",
	})
	require.NoError(t, err)
	require.Equal(t, []homefacts.LeadRestriction{{Restricted: true}}, o.gotR, "restricted, with no lead")
}

func TestAccountsHome_InvoiceQueue_FlagsTheOnesPastTheCutoff_AndNamesThemInOneCall(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{queues: map[string]homefacts.WaitingOrders{"packed": {Total: 11, OverCutoff: 1, Oldest: []homefacts.OrderRow{
		{ID: "o1", Number: "SO-0100", CustomerLeadID: "l1", Items: 6, TotalPaise: 4230000, At: now.Add(-30 * time.Hour)},
		{ID: "o2", Number: "SO-0101", CustomerLeadID: "l1", Items: 2, TotalPaise: 100, At: now.Add(-2 * time.Hour)},
	}}}}
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sai Medicals", City: "Pune"}}}
	s, err := handler(o, l, &fakeAssigned{}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindAccounts, Has: has("orders.invoices.read"), Scope: leadscope.All(), Tier: "all",
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, l.calls.Load(), "one names call for the whole answer")
	require.Equal(t, []string{"l1"}, l.asked, "each lead once")
	w := s.Widgets.InvoicesToRaise
	require.EqualValues(t, 11, w.Count)
	require.Equal(t, []query.InvoiceToRaise{
		{ID: "o1", Ref: "SO-0100", Name: "Sai Medicals", Place: "Pune", Items: 6, Flag: new("over_24h"), AmountPaise: 4230000},
		{ID: "o2", Ref: "SO-0101", Name: "Sai Medicals", Place: "Pune", Items: 2, AmountPaise: 100},
	}, w.Items)
}

func TestAFailingFactFailsTheAnswer_NeverAHalfAnswer(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{err: errors.New("db down")}
	_, err := handler(o, &fakeLeads{}, &fakeAssigned{}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindOwner, Has: has("orders.orders.read_all"), Scope: leadscope.All(), Tier: "all",
	})
	require.ErrorContains(t, err, "db down")
}
