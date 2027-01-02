package query_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/stretchr/testify/require"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
func (f *fakeOrders) RecentPayments(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _, _ int) ([]homefacts.PaymentRow, error) {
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
		Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Targets: &fakeTargets{}, People: &fakePeople{}, Tasks: &fakePeople{}, Layouts: &fakeLayouts{}, Board: &fakeBoard{}, Performance: &fakePerformance{}, Now: func() time.Time { return now },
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
	for name, kind := range map[string]query.Kind{"owner": query.KindOwner, "accounts": query.KindAccounts} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, l := &fakeOrders{}, &fakeLeads{}
			s, err := handler(o, l, &fakeAssigned{}).Handle(t.Context(), query.Query{TenantID: tenantID, Kind: kind, Has: has(), Scope: leadscope.All(), Tier: "all"})
			require.NoError(t, err)
			// The caller's own figures need no permission.
			s.Widgets.Workday, s.Widgets.Pipeline, s.Widgets.Leaderboard = nil, nil, nil
			require.Equal(t, query.Widgets{}, s.Widgets)
			require.Zero(t, o.calls.Load(), "no permission, no read")
		})
	}
}

func TestTheCallersOwnFigures_NeedNoPermission(t *testing.T) {
	t.Parallel()
	own := leadscope.Resolve(leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"}, nil)
	o := &fakeOrders{}
	s, err := handler(o, &fakeLeads{}, &fakeAssigned{ids: []string{"l1"}}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindRep, Has: has(), Scope: own, Tier: "own",
	})
	require.NoError(t, err)
	require.NotNil(t, s.Widgets.Workday)
	require.NotNil(t, s.Widgets.MyOrders)
	require.NotNil(t, s.Widgets.FollowUps)
	require.Nil(t, s.Widgets.TeamPerformance)
	for _, r := range o.gotR {
		require.True(t, r.Restricted, "never wider than the caller's own leads")
	}
}

func TestScopeIsResolvedOnce_AndEveryWidgetReadsInsideIt(t *testing.T) {
	t.Parallel()
	team := leadscope.Resolve(leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"}, nil)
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

type fakeDispatch struct {
	mu    sync.Mutex
	state homefacts.DispatchState
	calls int
	gotR  []homefacts.LeadRestriction
}

func (f *fakeDispatch) State(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _, _ time.Time, _, _ int) (homefacts.DispatchState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.gotR = append(f.gotR, r)
	return f.state, nil
}

type fakeInventory struct {
	mu     sync.Mutex
	alerts homefacts.StockAlerts
	names  map[string]string
	calls  int
	asked  []string
}

func (f *fakeInventory) StockAlerts(context.Context, tenancy.ID, time.Time, int) (homefacts.StockAlerts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.alerts, nil
}

func (f *fakeInventory) ProductNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.asked = ids
	return f.names, nil
}

type deps struct {
	o  *fakeOrders
	l  *fakeLeads
	d  *fakeDispatch
	i  *fakeInventory
	r  *fakeReminders
	id *fakeIdentity
	q  *fakeQueue // the caller's approver queue; nil binds none
	p  *fakePeople
	ly *fakeLayouts
	b  *fakeBoard
	pf *fakePerformance
}

// handlerFull builds the handler over the given fakes; a fake left nil is an empty one.
func handlerFull(f deps) query.SummaryHandler {
	return query.NewSummaryHandler(query.Deps{
		Orders: cmpOr(f.o, &fakeOrders{offset: 330}), Leads: cmpOr(f.l, &fakeLeads{}), Companies: fakeCompanies{}, Assigned: &fakeAssigned{},
		Dispatch: cmpOr(f.d, &fakeDispatch{}), Inventory: cmpOr(f.i, &fakeInventory{}),
		Reminders: cmpOr(f.r, &fakeReminders{}), Identity: cmpOr(f.id, &fakeIdentity{}), Targets: &fakeTargets{},
		People: cmpOr(f.p, &fakePeople{}), Tasks: cmpOr(f.p, &fakePeople{}),
		Layouts: cmpOr(f.ly, &fakeLayouts{}), Board: cmpOr(f.b, &fakeBoard{}), Performance: cmpOr(f.pf, &fakePerformance{}),
		Now: func() time.Time { return now },
	})
}

// askWith asks the Home with the given fakes.
func askWith(t *testing.T, f deps, kind query.Kind, perms ...string) query.Summary {
	t.Helper()
	s, err := handlerFull(f).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: kind, Has: has(perms...), Scope: leadscope.All(), Tier: "all",
	})
	require.NoError(t, err)
	return s
}

// Review FG-M1: a note carries its customer lead, so the rows are named in the one names call,
// and the orders are not read at all by a Home that needs no order size.
func TestOnTheRoad_NamesTheCustomerOfEachNote_FromTheNoteItself_InOneCall(t *testing.T) {
	t.Parallel()
	d := &fakeDispatch{state: homefacts.DispatchState{OnRoad: 2, Late: 1, Road: []homefacts.Consignment{
		{ID: "c1", OrderID: "o1", CustomerLeadID: "l1", ExpectedAt: now.AddDate(0, 0, -2)},
		{ID: "c2", OrderID: "o2", CustomerLeadID: "l2", ExpectedAt: now.AddDate(0, 0, 1)},
	}}}
	o := &fakeOrders{offset: 330}
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sanjivani Medicals", City: "Latur"}, "l2": {Name: "Mahalaxmi", City: "Sangli"}}}
	s := askWith(t, deps{o: o, l: l, d: d}, query.KindOffice, "dispatch.consignment_notes.read")
	require.Equal(t, []query.RoadItem{
		{ID: "c1", Name: "Sanjivani Medicals", City: "Latur", LateDays: 2, ETA: "2026-11-22"},
		{ID: "c2", Name: "Mahalaxmi", City: "Sangli", ETA: "2026-11-25"},
	}, s.Widgets.OnTheRoad.Items)
	require.EqualValues(t, 1, l.calls.Load(), "one names call for the whole answer")
	require.Empty(t, o.gotR, "no order is read to name a note")

	d2 := &fakeDispatch{}
	s = askWith(t, deps{d: d2}, query.KindOffice)
	require.Nil(t, s.Widgets.OnTheRoad)
	require.Zero(t, d2.calls, "no permission, no read")
}

// Review RG1-C2: the dispatch widgets read inside the caller's lead scope, exactly like the
// dispatch list (a note follows its order's scope).
func TestDispatchWidgets_ReadInsideTheCallersLeadScope(t *testing.T) {
	t.Parallel()
	own := leadscope.Resolve(leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"}, nil)
	d := &fakeDispatch{state: homefacts.DispatchState{OnRoad: 1, Road: []homefacts.Consignment{{ID: "c1", OrderID: "o1", CustomerLeadID: "l1"}}}}
	o := &fakeOrders{offset: 330}
	a := &fakeAssigned{ids: []string{"l1"}}
	_, err := query.NewSummaryHandler(query.Deps{
		Orders: o, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: a, Dispatch: d, Inventory: &fakeInventory{},
		Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Targets: &fakeTargets{}, People: &fakePeople{}, Tasks: &fakePeople{}, Layouts: &fakeLayouts{}, Board: &fakeBoard{}, Performance: &fakePerformance{}, Now: func() time.Time { return now },
	}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindOffice, Has: has("dispatch.consignment_notes.read"), Scope: own, Tier: "own",
	})
	require.NoError(t, err)
	scoped := homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{"l1"}}
	require.Equal(t, []homefacts.LeadRestriction{scoped}, d.gotR, "the notes are read inside the scope")
	require.Empty(t, o.gotR, "a note names its own lead: no order read")
}

// Review RG1-M4: the scope is turned into lead ids only when a wanted fact reads inside it.
func TestTheScopeIsNotResolved_WhenNoWantedFactReadsInsideIt(t *testing.T) {
	t.Parallel()
	own := leadscope.Resolve(leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"}, nil)
	a := &fakeAssigned{ids: []string{"l1"}}
	_, err := query.NewSummaryHandler(query.Deps{
		Orders: &fakeOrders{offset: 330}, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: a, Dispatch: &fakeDispatch{},
		Inventory: &fakeInventory{}, Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Targets: &fakeTargets{}, People: &fakePeople{}, Tasks: &fakePeople{}, Layouts: &fakeLayouts{}, Board: &fakeBoard{}, Performance: &fakePerformance{}, Now: func() time.Time { return now },
	}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindOffice, Has: has("inventory.stock.read"), Scope: own, Tier: "own",
	})
	require.NoError(t, err)
	require.Zero(t, a.calls.Load(), "a stock-only Home pays no scope query")
}

func TestStockAlerts_AreRows_FlaggedByKind(t *testing.T) {
	t.Parallel()
	i := &fakeInventory{alerts: homefacts.StockAlerts{Items: []homefacts.StockAlert{
		{Kind: "batch_expiring", ProductName: "Azee 250", BatchNumber: "B7", Expiry: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), BatchID: "b1", Quantity: 12},
		{Kind: "batch_expired", ProductName: "Cefix", BatchNumber: "B2", Expiry: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC), BatchID: "b2", Quantity: 3},
	}}}
	s := askWith(t, deps{i: i}, query.KindOffice, "inventory.stock.read")
	rows := s.Widgets.StockAlerts.Items
	require.Len(t, rows, 2)
	require.Equal(t, query.Row{ID: "b1", Kind: "batch_expiring", Flag: new("expiring"), Subject: query.Subject{Product: "Azee 250", Batch: "B7", Days: new(int64(37)), Boxes: new(int64(12))}}, rows[0])
	require.Equal(t, query.Row{ID: "b2", Kind: "batch_expired", Flag: new("expired"), Subject: query.Subject{Product: "Cefix", Batch: "B2", Days: new(int64(10)), Boxes: new(int64(3))}}, rows[1])
	other := &fakeInventory{alerts: homefacts.StockAlerts{Items: []homefacts.StockAlert{
		{Kind: "low_stock", ProductName: "Dolo", ProductID: "p3", Quantity: 10, ReorderLevel: 20},
		{Kind: "batch_held", ProductName: "Zinc", BatchNumber: "B9", BatchID: "b4", Quantity: 5},
	}}}
	require.Equal(t, []query.Row{
		{ID: "p3", Kind: "low_stock", Flag: new("low"), Subject: query.Subject{Product: "Dolo", Boxes: new(int64(10)), Items: new(int64(20))}},
		{ID: "b4", Kind: "batch_held", Flag: new("held"), Subject: query.Subject{Product: "Zinc", Batch: "B9", Boxes: new(int64(5))}},
	}, askWith(t, deps{i: other}, query.KindOffice, "inventory.stock.read").Widgets.StockAlerts.Items)
	require.Nil(t, askWith(t, deps{i: i}, query.KindOffice).Widgets.StockAlerts)
}

func TestTopProducts_AreNamedBars_BestFirst_InOneNameCall(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, topProducts: []homefacts.ProductSale{{ProductID: "p1", SoldPaise: 5000}, {ProductID: "p2", SoldPaise: 3000}, {ProductID: "gone", SoldPaise: 100}}}
	i := &fakeInventory{names: map[string]string{"p1": "Azee 250", "p2": "Cefix 200"}}
	s := askWith(t, deps{o: o, i: i}, query.KindOwner, "inventory.catalog.read", "orders.orders.read_all")
	s.Widgets.TopProducts.Drill = query.Drill{} // drills are pinned in member_figures_test.go
	require.Equal(t, &query.TopProducts{Period: "2026-11", Items: []query.Bar{
		{ID: "p1", Label: "Azee 250", ValuePaise: 5000}, {ID: "p2", Label: "Cefix 200", ValuePaise: 3000},
	}}, s.Widgets.TopProducts, "a product with no name (gone from the catalogue) cannot be labelled and is left out")
	require.Equal(t, []string{"p1", "p2", "gone"}, i.asked)

	require.Nil(t, askWith(t, deps{o: o, i: i}, query.KindOwner, "orders.orders.read_all").Widgets.TopProducts, "needs the catalogue permission too")
}
