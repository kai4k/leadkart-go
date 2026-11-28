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
}

// handlerFull builds the handler over the given fakes; a fake left nil is an empty one.
func handlerFull(f deps) query.SummaryHandler {
	return query.NewSummaryHandler(query.Deps{
		Orders: cmpOr(f.o, &fakeOrders{offset: 330}), Leads: cmpOr(f.l, &fakeLeads{}), Companies: fakeCompanies{}, Assigned: &fakeAssigned{},
		Dispatch: cmpOr(f.d, &fakeDispatch{}), Inventory: cmpOr(f.i, &fakeInventory{}),
		Reminders: cmpOr(f.r, &fakeReminders{}), Identity: cmpOr(f.id, &fakeIdentity{}),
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
		{ID: "c3", OrderID: "o2", CustomerLeadID: "l2"},
	}}}
	o := &fakeOrders{offset: 330}
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sanjivani Medicals", City: "Latur"}, "l2": {Name: "Mahalaxmi", City: "Sangli"}}}
	s := askWith(t, deps{o: o, l: l, d: d}, query.KindOffice, "dispatch.consignment_notes.read")
	require.Equal(t, []query.RoadItem{
		{ID: "c1", Name: "Sanjivani Medicals", City: "Latur", LateDays: 2, ETA: "2026-11-22"},
		{ID: "c2", Name: "Mahalaxmi", City: "Sangli", ETA: "2026-11-25"},
		{ID: "c3", Name: "Mahalaxmi", City: "Sangli"},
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
	own, err := leadscope.Resolve(t.Context(), nil, tenantID, leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"})
	require.NoError(t, err)
	d := &fakeDispatch{state: homefacts.DispatchState{OnRoad: 1, Road: []homefacts.Consignment{{ID: "c1", OrderID: "o1", CustomerLeadID: "l1"}}}}
	o := &fakeOrders{offset: 330}
	a := &fakeAssigned{ids: []string{"l1"}}
	_, err = query.NewSummaryHandler(query.Deps{
		Orders: o, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: a, Dispatch: d, Inventory: &fakeInventory{},
		Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Now: func() time.Time { return now },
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
	own, err := leadscope.Resolve(t.Context(), nil, tenantID, leadscope.Input{MembershipID: "22222222-2222-2222-2222-222222222222"})
	require.NoError(t, err)
	a := &fakeAssigned{ids: []string{"l1"}}
	_, err = query.NewSummaryHandler(query.Deps{
		Orders: &fakeOrders{offset: 330}, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: a, Dispatch: &fakeDispatch{},
		Inventory: &fakeInventory{}, Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Now: func() time.Time { return now },
	}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: query.KindOffice, Has: has("inventory.stock.read"), Scope: own, Tier: "own",
	})
	require.NoError(t, err)
	require.Zero(t, a.calls.Load(), "a stock-only Home pays no scope query")
}

func TestStockAlerts_AreRows_FlaggedByKind(t *testing.T) {
	t.Parallel()
	i := &fakeInventory{alerts: homefacts.StockAlerts{Items: []homefacts.StockAlert{
		{Kind: "batch_expiring", ProductName: "Azee 250", BatchNumber: "B7", Expiry: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), BatchID: "b1"},
		{Kind: "batch_expired", ProductName: "Cefix", BatchNumber: "B2", Expiry: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC), BatchID: "b2"},
		{Kind: "low_stock", ProductName: "Dolo", ProductID: "p3"},
	}}}
	s := askWith(t, deps{i: i}, query.KindOffice, "inventory.stock.read")
	rows := s.Widgets.StockAlerts.Items
	require.Len(t, rows, 3)
	require.Equal(t, query.Row{ID: "b1", Kind: "batch_expiring", Flag: new("expiring"), Subject: query.Subject{Product: "Azee 250", Batch: "B7", Days: new(int64(37))}}, rows[0])
	require.Equal(t, query.Row{ID: "b2", Kind: "batch_expired", Flag: new("expired"), Subject: query.Subject{Product: "Cefix", Batch: "B2", Days: new(int64(10))}}, rows[1])
	require.Equal(t, query.Row{ID: "p3", Kind: "low_stock", Flag: new("low"), Subject: query.Subject{Product: "Dolo"}}, rows[2])
	held := &fakeInventory{alerts: homefacts.StockAlerts{Items: []homefacts.StockAlert{{Kind: "batch_held", ProductName: "Zinc", BatchNumber: "B9", BatchID: "b4"}}}}
	require.Equal(t, []query.Row{{ID: "b4", Kind: "batch_held", Flag: new("held"), Subject: query.Subject{Product: "Zinc", Batch: "B9"}}},
		askWith(t, deps{i: held}, query.KindOffice, "inventory.stock.read").Widgets.StockAlerts.Items)
	require.Nil(t, askWith(t, deps{i: i}, query.KindOffice).Widgets.StockAlerts)
}

func TestTopProducts_AreNamedBars_BestFirst_InOneNameCall(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, topProducts: []homefacts.ProductSale{{ProductID: "p1", SoldPaise: 5000}, {ProductID: "p2", SoldPaise: 3000}, {ProductID: "gone", SoldPaise: 100}}}
	i := &fakeInventory{names: map[string]string{"p1": "Azee 250", "p2": "Cefix 200"}}
	s := askWith(t, deps{o: o, i: i}, query.KindOwner, "inventory.catalog.read", "orders.orders.read_all")
	require.Equal(t, &query.TopProducts{Period: "2026-11", Items: []query.Bar{
		{ID: "p1", Label: "Azee 250", ValuePaise: 5000}, {ID: "p2", Label: "Cefix 200", ValuePaise: 3000},
	}}, s.Widgets.TopProducts, "a product with no name (gone from the catalogue) cannot be labelled and is left out")
	require.Equal(t, []string{"p1", "p2", "gone"}, i.asked)

	require.Nil(t, askWith(t, deps{o: o, i: i}, query.KindOwner, "orders.orders.read_all").Widgets.TopProducts, "needs the catalogue permission too")
}
