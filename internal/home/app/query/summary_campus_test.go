package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// ownerScenario is one company on one morning, read by an owner who may see everything.
func ownerScenario() deps {
	o := &fakeOrders{
		offset: 330, terms: 30,
		queues: map[string]homefacts.WaitingOrders{
			"confirmed": {Total: 7, OverCutoff: 1, Oldest: []homefacts.OrderRow{{ID: "o0", CustomerLeadID: "l1", Items: 2, At: now.Add(-3 * time.Hour)}}},
			"packed":    {Total: 4, OverCutoff: 2, Oldest: []homefacts.OrderRow{{ID: "o1", Number: "SO-0412", CustomerLeadID: "l1", Items: 3, At: now.Add(-30 * time.Hour)}}},
			"invoiced":  {Total: 2},
		},
		counts: []homefacts.StateCount{{State: "quotation_approved", Count: 5}, {State: "confirmed", Count: 3}, {State: "cancelled", Count: 2}},
		recv: homefacts.Receivables{
			ToCollectPaise: 62000000, OverduePaise: 18000000, OpenInvoices: 9, OverdueInvoices: 3, OverdueCustomers: 3,
			Oldest: []homefacts.ReceivableRow{{InvoiceID: "i1", InvoiceNumber: "INV-1", CustomerLeadID: "l2", DueOn: time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC), OutstandingPaise: 6000000}},
		},
		collected: []homefacts.DayAmount{{Date: "2026-11-24", Paise: 1200000}},
		customers: map[string]homefacts.OrderRow{"o2": {Items: 2}, "o3": {Items: 3}}, // only the size is read from the orders
	}
	l := &fakeLeads{names: leadNames{
		"l1": {Name: "Sai Medicals", City: "Pune"}, "l2": {Name: "Samarth Agencies", City: "Pune"},
		"l3": {Name: "Sanjivani Medicals", City: "Latur"}, "l4": {Name: "Mahalaxmi Medical", City: "Sangli"},
	}}
	d := &fakeDispatch{state: homefacts.DispatchState{
		ToSend: 5, ToSendOver: 1, OnRoad: 4, Late: 2,
		Road:    []homefacts.Consignment{{ID: "c1", OrderID: "o2", CustomerLeadID: "l3", Docket: "CN-5507", ExpectedAt: now.AddDate(0, 0, -2)}},
		Waiting: []homefacts.Consignment{{ID: "c9", OrderID: "o3", CustomerLeadID: "l4", Carrier: "Speedline Cargo"}},
	}}
	i := &fakeInventory{alerts: homefacts.StockAlerts{
		Totals: map[string]int64{"batch_expiring": 2, "batch_expired": 1, "low_stock": 3, "batch_held": 1},
		Items: []homefacts.StockAlert{
			{Kind: "batch_expiring", BatchID: "b1", ProductName: "Azee 250", BatchNumber: "B7", Expiry: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)},
			{Kind: "batch_held", BatchID: "b4", ProductName: "Zinc", BatchNumber: "B9"},
		},
	}}
	r := &fakeReminders{agenda: homefacts.Agenda{DueToday: 12, Rows: []homefacts.Reminder{{ID: "r1", LeadName: "Dr. Mehta Clinic", City: "Pune", DueAt: now.Add(-time.Hour)}}}}
	id := &fakeIdentity{members: 2}
	first := homefacts.PendingRequest{ID: "q1", RequesterName: "Amit Deshmukh", CreatedAt: now}
	q := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 2, Oldest: []homefacts.PendingRequest{first},
		ByKind: map[string]homefacts.KindApprovals{"": {Count: 2, Oldest: first}}}}
	return deps{o: o, l: l, d: d, i: i, r: r, id: id, q: q}
}

var everything = []string{
	"crm.leads.read", "orders.orders.read", "inventory.stock.read", "dispatch.consignment_notes.read",
	"identity.users.view", "orders.payments.read", "identity.roles.approve", "orders.invoices.read",
}

func TestCampus_OneStationPerAppTheCallerMayOpen_ReadFromTheFactsOfThatApp(t *testing.T) {
	t.Parallel()
	s := askAs(t, ownerScenario(), query.KindOwner, everything...)
	c := s.Widgets.Campus
	require.NotNil(t, c)
	require.Equal(t, []query.Station{
		{Key: "leads", Count: 12, Attention: 0, Queue: query.StationQueue{Waiting: 12}},
		{Key: "orders", Count: 13, Attention: 3, Queue: query.StationQueue{Waiting: 13, Over24h: 3}},
		{Key: "stock", Count: 7, Attention: 2, Queue: query.StationQueue{Waiting: 7, Late: 1}},
		{Key: "dispatch", Count: 5, Attention: 3, Queue: query.StationQueue{Waiting: 5, Over24h: 1, Late: 2}},
		{Key: "team", Count: 2},
		{Key: "payments", Count: 3, Attention: 3, AmountPaise: new(int64(62000000)), Queue: query.StationQueue{Waiting: 9, Late: 3}},
	}, c.Stations)
	require.Equal(t, []query.Van{{ID: "c1", Ref: "CN-5507", City: "Latur", LateDays: 2}}, c.Vans)
	require.EqualValues(t, 8, *c.OrdersInToday, "today's orders, the cancelled ones left out")
	require.Equal(t, &query.PaymentsPeek{
		AmountPaise: 62000000, OverduePaise: 18000000, OverdueCustomers: 3, CameInTodayPaise: 1200000,
		Rows: []query.PeekRow{{ID: "i1", Name: "Samarth Agencies", Ref: "INV-1", Days: new(int64(38)), AmountPaise: new(int64(6000000))}},
	}, c.Peeks.Payments)
	require.Equal(t, &query.DispatchPeek{
		ToSend: 5, Late: 2,
		Rows: []query.PeekRow{{ID: "c9", Name: "Mahalaxmi Medical", Place: "Sangli", Items: new(int64(3))}},
	}, c.Peeks.Dispatch)
}

func TestCampus_AStationTheCallerMayNotOpenIsAbsent_AndItsFactsAreNotRead(t *testing.T) {
	t.Parallel()
	f := ownerScenario()
	s := askAs(t, f, query.KindOffice, "orders.orders.read")
	c := s.Widgets.Campus
	require.Len(t, c.Stations, 1)
	require.Equal(t, "orders", c.Stations[0].Key)
	require.Nil(t, c.Vans, "no dispatch permission: no vans")
	require.Nil(t, c.Peeks.Payments)
	require.Nil(t, c.Peeks.Dispatch)
	require.Zero(t, f.d.calls, "dispatch is never read")
	require.Zero(t, f.i.calls, "inventory is never read")
	require.Zero(t, f.id.calls)

	rep := askAs(t, ownerScenario(), query.KindRep, everything...)
	require.Nil(t, rep.Widgets.Campus, "the campus belongs to the owner and office Homes")
}

func TestToday_EachKindTheCallerMaySee_WithItsFirstRecord_AndNoKindWithNothingToDo(t *testing.T) {
	t.Parallel()
	s := askAs(t, ownerScenario(), query.KindOwner, everything...)
	require.Equal(t, &query.Today{Count: 5, Items: []query.Row{
		{ID: "o1", Kind: "orders_wait_for_invoice", Flag: new("over_24h"), Subject: query.Subject{Name: "Sai Medicals", Ref: "SO-0412", Minutes: new(int64(1800)), Items: new(int64(4))}},
		{ID: "i1", Kind: "overdue_to_collect", Flag: new("overdue"), Subject: query.Subject{Name: "Samarth Agencies", Ref: "INV-1", Days: new(int64(38)), Items: new(int64(3))}, AmountPaise: new(int64(18000000))},
		{ID: "c1", Kind: "late_deliveries", Flag: new("late"), Subject: query.Subject{Name: "Sanjivani Medicals", Place: "Latur", Days: new(int64(2)), Items: new(int64(2))}},
		{ID: "b1", Kind: "batch_expiring", Flag: new("expiring"), Subject: query.Subject{Product: "Azee 250", Batch: "B7", Days: new(int64(37)), Items: new(int64(2))}},
		{ID: "q1", Kind: "permission_requests", Subject: query.Subject{Name: "Amit Deshmukh", Items: new(int64(2))}},
	}}, s.Widgets.Today)

	// A kind whose gate the caller lacks is not in the list; one with nothing to do is not either.
	quiet := ownerScenario()
	quiet.q.approvals = homefacts.Approvals{}
	s = askAs(t, quiet, query.KindOwner)
	require.Equal(t, &query.Today{Items: []query.Row{}}, s.Widgets.Today, "nothing to do: an empty list, never null")

	rep := askAs(t, ownerScenario(), query.KindRep, "crm.leads.read")
	require.Equal(t, []string{"follow_ups_to_call"}, kindsOf(rep.Widgets.Today))
	office := askAs(t, ownerScenario(), query.KindOffice, everything...)
	require.Equal(t, []string{"orders_to_pack", "parcels_need_note", "late_deliveries", "batch_expiring", "batches_held", "orders_wait_for_invoice"}, kindsOf(office.Widgets.Today))
	accounts := askAs(t, ownerScenario(), query.KindAccounts, everything...)
	require.Equal(t, []string{"invoices_to_raise", "reminders_to_send"}, kindsOf(accounts.Widgets.Today))
}

// The approver's "today" lists one row per kind of request, each counting only its own kind (a
// permission request, a discount, a write-off), with that kind's longest-waiting requester and
// document; a kind with nothing waiting has no row.
func TestToday_OneApprovalRowPerKind_EachWithItsOwnCount(t *testing.T) {
	t.Parallel()
	perm := homefacts.PendingRequest{ID: "q1", RequesterName: "Amit Deshmukh", CreatedAt: now}
	disc := homefacts.PendingRequest{ID: "d1", Kind: homefacts.ApprovalKindDiscountOverride, RequesterName: "Ravi", Ref: "QT-0935", CreatedAt: now, DetailBps: 800, LimitBps: 500}
	wo := homefacts.PendingRequest{ID: "w1", Kind: homefacts.ApprovalKindWriteOff, RequesterName: "Neha", Ref: "SO-1042", CreatedAt: now, AmountPaise: 45000}
	q := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 6, Oldest: []homefacts.PendingRequest{perm, disc, wo}, ByKind: map[string]homefacts.KindApprovals{
		"": {Count: 1, Oldest: perm}, homefacts.ApprovalKindDiscountOverride: {Count: 3, Oldest: disc}, homefacts.ApprovalKindWriteOff: {Count: 2, Oldest: wo},
	}}}
	s := askAs(t, deps{q: q}, query.KindOwner)
	require.Equal(t, []query.Row{
		{ID: "q1", Kind: "permission_requests", Subject: query.Subject{Name: "Amit Deshmukh", Items: new(int64(1))}},
		{ID: "d1", Kind: "discount_requests", Subject: query.Subject{Name: "Ravi", Ref: "QT-0935", Items: new(int64(3))}},
		{ID: "w1", Kind: "write_off_requests", Subject: query.Subject{Name: "Neha", Ref: "SO-1042", Items: new(int64(2))}},
	}, s.Widgets.Today.Items)

	onlyDiscounts := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 3, Oldest: []homefacts.PendingRequest{disc},
		ByKind: map[string]homefacts.KindApprovals{homefacts.ApprovalKindDiscountOverride: {Count: 3, Oldest: disc}}}}
	require.Equal(t, []string{"discount_requests"}, kindsOf(askAs(t, deps{q: onlyDiscounts}, query.KindOwner).Widgets.Today))
}

func kindsOf(td *query.Today) []string {
	out := make([]string, 0, len(td.Items))
	for _, r := range td.Items {
		out = append(out, r.Kind)
	}
	return out
}
