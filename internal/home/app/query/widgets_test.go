package query_test

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/stretchr/testify/require"
	"sync"
	"testing"
	"time"
)

// X4E-3: an order a dispatch attempt holds (dispatching) is still in the invoiced queue: it is read with
// the other waiting states and counted in the orders station.
func TestPlan_DispatchQueueCountsDispatching(t *testing.T) {
	t.Parallel()
	f := ownerScenario()
	f.o.queues["dispatching"] = homefacts.WaitingOrders{Total: 3, OverCutoff: 1}

	s := askAs(t, f, query.KindOwner, everything...)

	var orders query.Station
	for _, st := range s.Widgets.Campus.Stations {
		if st.Key == "orders" {
			orders = st
		}
	}
	require.EqualValues(t, 16, orders.Count, "13 waiting plus the 3 dispatching")
	require.EqualValues(t, 4, orders.Attention)
	require.Contains(t, f.o.gotStates, "dispatching", "the queues read asks for it")
}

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
		{ID: "i1", Kind: "overdue_to_collect", Flag: new("overdue"), Subject: query.Subject{Name: "Samarth Agencies", Ref: "INV-1", Days: new(int64(38)), Items: new(int64(3))}, AmountPaise: new(int64(18000000))},
		{ID: "o1", Kind: "orders_wait_for_invoice", Flag: new("over_24h"), Subject: query.Subject{Name: "Sai Medicals", Ref: "SO-0412", Minutes: new(int64(1800)), Items: new(int64(4))}},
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
	require.Equal(t, []string{"late_deliveries", "batch_expiring", "orders_wait_for_invoice", "orders_to_pack", "parcels_need_note", "batches_held"}, kindsOf(office.Widgets.Today))
	accounts := askAs(t, ownerScenario(), query.KindAccounts, everything...)
	require.Equal(t, []string{"reminders_to_send", "invoices_to_raise"}, kindsOf(accounts.Widgets.Today))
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

func chequeKinds(s query.Summary) map[string]query.Row {
	out := map[string]query.Row{}
	if s.Widgets.Today == nil {
		return out
	}
	for _, r := range s.Widgets.Today.Items {
		out[r.Kind] = r
	}
	return out
}

func TestCheques_TheWidgetIsTheAccountsCountersAndNothingElse(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
		ToDeposit: homefacts.ChequeTotal{Count: 4, Paise: 9500000}, PostDated7d: homefacts.ChequeTotal{Count: 2, Paise: 1200000},
		InClearing: homefacts.ChequeTotal{Count: 3, Paise: 4000000}, BouncedOpen: homefacts.ChequeTotal{Count: 1, Paise: 500000},
	}}
	s := ask(t, o, &fakeLeads{}, query.KindAccounts, "orders.payments.read")
	require.Equal(t, &query.Cheques{
		ToDeposit: query.ChequeTotal{Count: 4, Paise: 9500000}, PostDated7d: query.ChequeTotal{Count: 2, Paise: 1200000},
		InClearing: query.ChequeTotal{Count: 3, Paise: 4000000}, BouncedOpen: query.ChequeTotal{Count: 1, Paise: 500000},
	}, s.Widgets.Cheques)

	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindAccounts).Widgets.Cheques, "no payments permission, absent")
	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindRep, "orders.payments.read").Widgets.Cheques, "the rep Home has no cheque widget")
}

func TestCheques_ToDepositRow_AmberAfterTwoDays_RedNearStale(t *testing.T) {
	t.Parallel()
	today := expiry.BusinessDay(now, 330)
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos", City: "Pune"}}}
	cases := []struct {
		name     string
		dated    time.Time
		wantFlag string
	}{
		{"dated today", today, ""},
		{"two days past is still on time", today.AddDate(0, 0, -2), ""},
		{"three days past is amber", today.AddDate(0, 0, -3), "late"},
		{"inside a week of going stale is red", today.AddDate(0, -3, 5), "overdue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
				ToDeposit: homefacts.ChequeTotal{Count: 4, Paise: 9500000},
				FirstToDeposit: &homefacts.ChequeRow{ID: "c1", CustomerLeadID: "l1", Number: "004521", DraweeBank: "HDFC Bank",
					ChequeDate: tc.dated, StaleOn: tc.dated.AddDate(0, 3, 0), AmountPaise: 2000000},
			}}
			row, ok := chequeKinds(ask(t, o, l, query.KindAccounts, "orders.payments.read"))["cheques_to_deposit"]
			require.True(t, ok)
			require.Equal(t, "c1", row.ID)
			require.EqualValues(t, 9500000, *row.AmountPaise, "the row carries the total to deposit")
			require.EqualValues(t, 4, *row.Subject.Items)
			require.Equal(t, "Sharma Medicos", row.Subject.Name)
			require.Equal(t, "004521", row.Subject.Ref)
			if tc.wantFlag == "" {
				require.Nil(t, row.Flag)
			} else {
				require.NotNil(t, row.Flag)
				require.Equal(t, tc.wantFlag, *row.Flag)
			}
		})
	}
}

func TestCheques_NoticeRow_CountsDaysLeftAndGoesRedOncePast(t *testing.T) {
	t.Parallel()
	today := expiry.BusinessDay(now, 330)
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos"}}}
	for _, tc := range []struct {
		name     string
		due      time.Time
		wantDays int64
		wantFlag string
	}{
		{"plenty of time", today.AddDate(0, 0, 20), 20, ""},
		{"within five days is amber", today.AddDate(0, 0, 5), 5, "late"},
		{"past the thirty days is red", today.AddDate(0, 0, -2), -2, "overdue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
				BouncedOpen: homefacts.ChequeTotal{Count: 2, Paise: 100}, NoticesDue: 2,
				FirstNoticeDue: &homefacts.NoticeRow{ChequeID: "c9", CustomerLeadID: "l1", Number: "004599", NoticeDueBy: tc.due},
			}}
			row, ok := chequeKinds(ask(t, o, l, query.KindOwner, "orders.payments.read"))["cheque_notices_due"]
			require.True(t, ok)
			require.Equal(t, tc.wantDays, *row.Subject.Days)
			require.EqualValues(t, 2, *row.Subject.Items)
			if tc.wantFlag == "" {
				require.Nil(t, row.Flag)
			} else {
				require.Equal(t, tc.wantFlag, *row.Flag)
			}
		})
	}
}

// The owner Home says how many bounced cheques are open and what they add up to, on the latest one; a
// count is neutral, so it carries no flag; the Accounts Home has the notices row instead (RCV-M11).
func TestCheques_OwnerSeesTheOpenBounces(t *testing.T) {
	t.Parallel()
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos"}}}
	o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
		BouncedOpen:   homefacts.ChequeTotal{Count: 3, Paise: 750000},
		LatestBounced: &homefacts.ChequeRow{ID: "c7", CustomerLeadID: "l1", Number: "004577", DraweeBank: "ICICI Bank", AmountPaise: 250000},
	}}
	row, ok := chequeKinds(ask(t, o, l, query.KindOwner, "orders.payments.read"))["cheques_bounced"]
	require.True(t, ok)
	require.Equal(t, "c7", row.ID)
	require.EqualValues(t, 3, *row.Subject.Items)
	require.EqualValues(t, 750000, *row.AmountPaise)
	require.Equal(t, "Sharma Medicos", row.Subject.Name)
	require.Nil(t, row.Flag, "a count is neutral")
	_, onAccounts := chequeKinds(ask(t, o, l, query.KindAccounts, "orders.payments.read"))["cheques_bounced"]
	require.False(t, onAccounts)
	_, without := chequeKinds(ask(t, o, l, query.KindOwner))["cheques_bounced"]
	require.False(t, without, "no payments permission, absent")
}

// GOR-M3: two rows of one tier and one amount keep the order the Home lists its kinds in (the owner
// Home lists cheques to deposit before bounced cheques), through the whole Today build.
func TestToday_EqualTierAndAmountKeepTheHomeOrder(t *testing.T) {
	t.Parallel()
	today := expiry.BusinessDay(now, 330)
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos"}}}
	o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
		ToDeposit: homefacts.ChequeTotal{Count: 1, Paise: 500000},
		FirstToDeposit: &homefacts.ChequeRow{ID: "c1", CustomerLeadID: "l1", Number: "004521", DraweeBank: "HDFC Bank",
			ChequeDate: today, StaleOn: today.AddDate(0, 3, 0), AmountPaise: 500000},
		BouncedOpen:   homefacts.ChequeTotal{Count: 1, Paise: 500000},
		LatestBounced: &homefacts.ChequeRow{ID: "c7", CustomerLeadID: "l1", Number: "004577", DraweeBank: "ICICI Bank", AmountPaise: 500000},
	}}
	s := ask(t, o, l, query.KindOwner, "orders.payments.read")
	require.NotNil(t, s.Widgets.Today)
	var kinds []string
	for _, r := range s.Widgets.Today.Items {
		kinds = append(kinds, r.Kind)
	}
	require.Equal(t, []string{"cheques_to_deposit", "cheques_bounced"}, kinds)
}

func TestCheques_NothingToDoSendsNoKind(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330}
	require.Empty(t, chequeKinds(ask(t, o, &fakeLeads{}, query.KindAccounts, "orders.payments.read")))
}

func ask(t *testing.T, o *fakeOrders, l *fakeLeads, kind query.Kind, perms ...string) query.Summary {
	t.Helper()
	s, err := handler(o, l, &fakeAssigned{}).Handle(t.Context(), query.Query{
		TenantID: tenantID, Kind: kind, Has: has(perms...), Scope: leadscope.All(), Tier: "all",
	})
	require.NoError(t, err)
	return s
}

func TestPaymentsAge_ReadsTheReceivables_ByDaysPastDue(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, terms: 30, recv: homefacts.Receivables{
		ToCollectPaise: 62000000, OverduePaise: 18000000, CustomersOver30: 3,
		Buckets: homefacts.ReceivableBuckets{NotDue: 29000000, D1to30: 15000000, D31to60: 12000000, D61to90: 4000000, Over90: 2000000},
	}}
	for _, kind := range []query.Kind{query.KindOwner, query.KindAccounts} {
		s := ask(t, o, &fakeLeads{}, kind, "orders.payments.read")
		require.Equal(t, &query.PaymentsAge{
			ToCollectPaise: 62000000, OverduePaise: 18000000, CustomersOver30: 3,
			Buckets: []query.Bucket{{ID: "not_due", Paise: 29000000}, {ID: "1-30", Paise: 15000000}, {ID: "31-60", Paise: 12000000}, {ID: "61-90", Paise: 4000000}, {ID: "90+", Paise: 2000000}},
		}, s.Widgets.PaymentsAge, kind)
	}
	require.Equal(t, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), o.gotAsOf, "aged as of the business date the request began on")

	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindOwner).Widgets.PaymentsAge, "no payments permission, absent")
	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindRep, "orders.payments.read").Widgets.PaymentsAge, "the rep Home has no such widget")
}

func TestCollections_LaysTheWeekOutOldestFirst_QuietDaysAreZero(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, collected: []homefacts.DayAmount{{Date: "2026-11-24", Paise: 1200000}, {Date: "2026-11-20", Paise: 700000}}}
	s := ask(t, o, &fakeLeads{}, query.KindAccounts, "orders.payments.read")
	c := s.Widgets.Collections
	require.Len(t, c.Days, 7)
	require.Equal(t, query.Collection{Date: "2026-11-18", Paise: 0}, c.Days[0])
	require.Equal(t, query.Collection{Date: "2026-11-24", Paise: 1200000}, c.Days[6])
	require.EqualValues(t, 1200000, c.TodayPaise)
	require.EqualValues(t, 1900000, c.WeekPaise)
	// The week is the company's: six business days back to the end of today (+05:30).
	require.Equal(t, time.Date(2026, 11, 17, 18, 30, 0, 0, time.UTC), o.gotFrom)
	require.Equal(t, time.Date(2026, 11, 24, 18, 30, 0, 0, time.UTC), o.gotTo)
	// ... by the one business-day conversion the orders list's placed days use (integration todo 2).
	today := expiry.BusinessDay(now, 330)
	require.Equal(t, expiry.DayStart(today.AddDate(0, 0, -6), 330), o.gotFrom)
	require.Equal(t, expiry.DayStart(today.AddDate(0, 0, 1), 330), o.gotTo)
}

func TestPaymentReminders_NameTheOverdueInvoices_DueIsTheStoredDueDate(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
	o := &fakeOrders{offset: 330, terms: 30, recv: homefacts.Receivables{OverdueInvoices: 3, Oldest: []homefacts.ReceivableRow{
		{InvoiceID: "i1", InvoiceNumber: "INV/2026-27/00041", CustomerLeadID: "l1", DueOn: due, OutstandingPaise: 6000000},
	}}}
	l := &fakeLeads{names: leadNames{"l1": {Name: "Samarth Agencies", City: "Pune"}}}
	s := ask(t, o, l, query.KindAccounts, "orders.payments.read")
	require.Equal(t, &query.PaymentReminders{Count: 3, Items: []query.PaymentReminder{
		{ID: "i1", Ref: "INV/2026-27/00041", Name: "Samarth Agencies", Due: "2026-10-02", Days: 53, AmountPaise: 6000000},
	}}, s.Widgets.PaymentReminders)
}

// Review RG1-I1: the activity is the payments received, so it follows the payments
// permission (the one GET /orders/payments asks), never identity.users.view.
func TestRecentActivity_IsThePaymentsReceived_ForWhoMayReadPayments(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC)
	o := &fakeOrders{offset: 330, payments: []homefacts.PaymentRow{{ID: "p1", CustomerLeadID: "l1", AmountPaise: 1200000, At: at}}}
	l := &fakeLeads{names: leadNames{"l1": {Name: "Mahalaxmi Medical"}}}
	s := ask(t, o, l, query.KindOwner, "orders.payments.read")
	require.Equal(t, []query.Activity{{
		ID: "p1", Kind: "payment_received", At: "2026-11-24T09:30:00+05:30",
		Subject: query.Subject{Name: "Mahalaxmi Medical"}, AmountPaise: new(int64(1200000)),
	}}, s.Widgets.RecentActivity.Items)
	require.Nil(t, ask(t, o, l, query.KindOwner).Widgets.RecentActivity)
	require.Nil(t, ask(t, o, l, query.KindOwner, "identity.users.view", "orders.orders.read_all").Widgets.RecentActivity,
		"viewing users and reading orders is not reading payments")
}

func TestPackingProgress_CountsThePackedAgainstTheOrdersToPack(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{queues: map[string]homefacts.WaitingOrders{"packed": {Total: 9}, "confirmed": {Total: 7}}}
	s := ask(t, o, &fakeLeads{}, query.KindOffice, "orders.orders.read", "inventory.stock.read")
	require.Equal(t, &query.PackingProgress{Packed: 9, Total: 16, Items: []query.PackingOrder{}}, s.Widgets.PackingProgress)
	require.ElementsMatch(t, []string{"packed", "confirmed", "invoiced", "dispatching"}, o.gotStates, "one queues read serves the packing counts and the campus orders station")
	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindOffice, "orders.orders.read").Widgets.PackingProgress, "needs the stock permission too")
}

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
	require.NotNil(t, askAs(t, deps{r: r}, query.KindRep).Widgets.FollowUps, "the caller's own: no permission needed")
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
	s.Widgets.TeamPerformance.Drill = query.Drill{}
	require.Equal(t, &query.TeamPerformance{Period: "2026-11", Items: []query.TeamMember{
		{PersonID: "p1", Name: "Priya Nair", SoldPaise: 69000000}, {PersonID: "p2", Name: "Amit Deshmukh", SoldPaise: 100},
	}}, s.Widgets.TeamPerformance, "a seller with no resolvable name is left out")
	require.Equal(t, []string{"m1", "m2", "m3"}, i.asked)
	require.NotContains(t, string(mustJSON(t, s.Widgets.TeamPerformance)), "target", "Go stores no targets: the key is never sent")
}

// The Home's list cards show the top rows of their list and the web links the rest ("View all"):
// every list is cut to one number, whatever the facts hold. The facts here hold twice that.
const surplus = 2 * query.HomeListRows

func TestHomeListRows_AreFew_AndTheSameForEveryList(t *testing.T) {
	t.Parallel()
	require.Equal(t, 2, query.HomeListRows, "the web's Home fits its lists at this many rows (owner decision 2026-11-28)")
}

func TestEveryHomeList_IsCutToTheRowBudget_WhateverTheFactsHold(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)
	var orders []homefacts.OrderRow
	var payments []homefacts.PaymentRow
	var recv []homefacts.ReceivableRow
	var road []homefacts.Consignment
	var reminders []homefacts.Reminder
	var pending []homefacts.PendingRequest
	var alerts []homefacts.StockAlert
	names := leadNames{}
	for i := range surplus {
		id := fmt.Sprintf("x%d", i)
		names[id] = leadcontact.Contact{Name: id, City: "Pune"}
		orders = append(orders, homefacts.OrderRow{ID: id, Number: id, CustomerLeadID: id, At: now.Add(-time.Duration(i) * time.Hour)})
		payments = append(payments, homefacts.PaymentRow{ID: id, CustomerLeadID: id, At: now})
		recv = append(recv, homefacts.ReceivableRow{InvoiceID: id, InvoiceNumber: id, CustomerLeadID: id, DueOn: due.AddDate(0, 0, -30)})
		road = append(road, homefacts.Consignment{ID: id, OrderID: id, CustomerLeadID: id})
		reminders = append(reminders, homefacts.Reminder{ID: id, LeadID: id, LeadName: id, DueAt: due})
		pending = append(pending, homefacts.PendingRequest{ID: id, RequesterName: id, CreatedAt: due})
		alerts = append(alerts, homefacts.StockAlert{Kind: homefacts.AlertBatchExpiring, ProductName: id, BatchID: id, Expiry: now.AddDate(0, 0, 10)})
	}
	o := &fakeOrders{
		offset: 330, recent: orders, payments: payments,
		recv:   homefacts.Receivables{OverdueInvoices: 40, Oldest: recv},
		queues: map[string]homefacts.WaitingOrders{"packed": {Total: 40, Oldest: orders}},
	}
	l := &fakeLeads{names: names}
	d := &fakeDispatch{state: homefacts.DispatchState{OnRoad: 40, Road: road}}
	i := &fakeInventory{alerts: homefacts.StockAlerts{Items: alerts}}
	r := &fakeReminders{agenda: homefacts.Agenda{DueToday: 40, Rows: reminders}}
	q := &fakeQueue{decides: true, approvals: homefacts.Approvals{Count: 40, Oldest: pending}}
	f := deps{o: o, l: l, d: d, i: i, r: r, q: q}

	owner := askAs(t, f, query.KindOwner, "orders.payments.read", "dispatch.consignment_notes.read", "inventory.stock.read")
	require.Len(t, owner.Widgets.Approvals.Items, query.HomeListRows, "approvals")
	require.EqualValues(t, 40, owner.Widgets.Approvals.Count, "the queue's own count stays: the web says View all 40")
	require.Len(t, owner.Widgets.RecentActivity.Items, query.HomeListRows, "activity")

	office := askAs(t, f, query.KindOffice, "dispatch.consignment_notes.read", "inventory.stock.read", "orders.payments.read")
	require.Len(t, office.Widgets.OnTheRoad.Items, query.HomeListRows, "on the road (the campus keeps drawing its own vans)")
	require.Len(t, office.Widgets.StockAlerts.Items, query.HomeListRows, "stock alerts")

	rep := askAs(t, f, query.KindRep, "crm.leads.read", "orders.orders.read")
	require.Len(t, rep.Widgets.FollowUps.Items, query.HomeListRows, "follow-ups")
	require.EqualValues(t, 40, rep.Widgets.FollowUps.Count)
	require.Len(t, rep.Widgets.MyOrders.Items, query.HomeListRows, "my orders")

	accounts := askAs(t, f, query.KindAccounts, "orders.invoices.read", "orders.payments.read")
	require.Len(t, accounts.Widgets.InvoicesToRaise.Items, query.HomeListRows, "invoices to raise")
	require.EqualValues(t, 40, accounts.Widgets.InvoicesToRaise.Count)
	require.Len(t, accounts.Widgets.PaymentReminders.Items, query.HomeListRows, "payment reminders (the campus peeks read their own)")
	require.EqualValues(t, 40, accounts.Widgets.PaymentReminders.Count)
}

// The stock alerts are read a kind at a time; the card keeps the most urgent of them, in the order the facts list them.
func TestStockAlerts_KeepTheFirstOnesTheFactsList_AcrossKinds(t *testing.T) {
	t.Parallel()
	in := homefacts.StockAlerts{Items: []homefacts.StockAlert{
		{Kind: homefacts.AlertBatchExpired, ProductName: "A", BatchID: "b1", Expiry: now.AddDate(0, 0, -1)},
		{Kind: homefacts.AlertBatchExpiring, ProductName: "B", BatchID: "b2", Expiry: now.AddDate(0, 0, 5)},
		{Kind: homefacts.AlertBatchHeld, ProductName: "C", BatchID: "b3"},
		{Kind: homefacts.AlertLowStock, ProductName: "D", ProductID: "p4"},
	}}
	s := askWith(t, deps{i: &fakeInventory{alerts: in}}, query.KindOffice, "inventory.stock.read")
	var got []string
	for _, row := range s.Widgets.StockAlerts.Items {
		got = append(got, row.ID)
	}
	require.Equal(t, []string{"b1", "b2"}, got)
}

// The tests run on 2026-11-24 (business day 24 of 30); October has 31 days.

func TestOwnerHome_SalesTarget_PaceAgainstLastMonthAndTheGoal(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330,
		// 100 on each of October's first 24 days, then 200 on November 1 and 50 on November 24
		byDay: append(append(daysOf(0, 24, 100), homefacts.DayIndexAmount{Day: 31, Paise: 200}), homefacts.DayIndexAmount{Day: 31 + 23, Paise: 50}),
		goals: map[string]int64{"m1": 650000, "m2": 350000},
	}
	s := ask(t, o, &fakeLeads{}, query.KindOwner, "orders.orders.read_all")
	w := s.Widgets.SalesTarget
	require.NotNil(t, w)
	require.Equal(t, "2026-11", w.Period)
	require.Equal(t, 24, w.Day)
	require.Equal(t, 30, w.Days)
	require.EqualValues(t, 2400, w.PreviousPacePaise, "October's first 24 days")
	require.Len(t, w.Series, 24)
	require.EqualValues(t, 200, w.Series[0], "cumulative from the first day")
	require.EqualValues(t, 250, w.Series[23])
	require.EqualValues(t, 250, w.SoldPaise)
	require.NotNil(t, w.GoalPaise)
	require.EqualValues(t, 1000000, *w.GoalPaise, "the sum of the targets in scope")
	require.True(t, o.gotMembers[0].All, "the owner's goal is the whole company's")
}

func TestOwnerHome_SalesTarget_NoGoalWhileNoTargetIsSet(t *testing.T) {
	t.Parallel()
	s := ask(t, &fakeOrders{offset: 330}, &fakeLeads{}, query.KindOwner, "orders.orders.read_all")
	require.NotNil(t, s.Widgets.SalesTarget)
	require.Nil(t, s.Widgets.SalesTarget.GoalPaise, "absent, never zero")
	require.NotContains(t, string(mustJSON(t, s.Widgets.SalesTarget)), "goal_paise", "not on the wire")
}

func TestRepHome_Target_IsTheCallersOwn_AndAbsentWithoutOne(t *testing.T) {
	t.Parallel()
	rep := "22222222-2222-2222-2222-222222222222"
	own := leadscope.Resolve(leadscope.Input{MembershipID: rep}, nil)
	run := func(o *fakeOrders) query.Summary {
		s, err := handler(o, &fakeLeads{}, &fakeAssigned{}).Handle(t.Context(), query.Query{
			TenantID: tenantID, MembershipID: rep, Kind: query.KindRep, Has: has("orders.orders.read"), Scope: own, Tier: "own",
		})
		require.NoError(t, err)
		return s
	}
	s := run(&fakeOrders{offset: 330, goals: map[string]int64{rep: 650000}, memberSales: map[string]int64{rep: 510000}})
	s.Widgets.Target.Drill = query.Drill{}
	require.Equal(t, &query.Target{Period: "2026-11", SoldPaise: 510000, TargetPaise: 650000, DaysLeft: 6}, s.Widgets.Target)
	require.Nil(t, s.Widgets.TeamPerformance, "a rep with no team has no team card")

	require.Nil(t, run(&fakeOrders{offset: 330, memberSales: map[string]int64{rep: 510000}}).Widgets.Target, "no target, no card")
}

func TestRepHome_ATeamCaller_SeesTheirTeamAgainstTargets(t *testing.T) {
	t.Parallel()
	mgr, a := "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	o := &fakeOrders{offset: 330,
		sellers:     []homefacts.SellerSale{{MembershipID: a, SoldPaise: 400}},
		memberSales: map[string]int64{a: 400, mgr: 50},
		goals:       map[string]int64{a: 900, mgr: 100},
	}
	names := &fakeIdentity{names: map[string]homefacts.MemberName{a: {PersonID: "p-a", Name: "Asha"}, mgr: {PersonID: "p-m", Name: "Manoj"}}}
	nodes, err := fakeTeam{a}.Subtree(t.Context(), tenantID, mgr)
	require.NoError(t, err)
	scope := leadscope.Resolve(leadscope.Input{MembershipID: mgr, Team: true}, nodes)
	s, err := handlerFull(deps{o: o, id: names}).Handle(t.Context(), query.Query{
		TenantID: tenantID, MembershipID: mgr, Kind: query.KindRep, Has: has("orders.orders.read", "identity.users.view"), Scope: scope, Tier: "team",
	})
	require.NoError(t, err)
	require.NotNil(t, s.Widgets.TeamPerformance)
	require.Len(t, s.Widgets.TeamPerformance.Items, 2)
	item := s.Widgets.TeamPerformance.Items[0] // 400 of 900 is further behind than 50 of 100
	require.Equal(t, "Asha", item.Name)
	require.NotNil(t, item.TargetPaise)
	require.EqualValues(t, 900, *item.TargetPaise)
	require.False(t, o.gotMembers[0].All, "a team caller's goals are their team's")
	// review TGR-M12: the caller's own goal and sales come out of the team's reads
	s.Widgets.Target.Drill = query.Drill{}
	require.Equal(t, &query.Target{Period: "2026-11", SoldPaise: 50, TargetPaise: 100, DaysLeft: 6}, s.Widgets.Target)
	require.Len(t, o.gotMembers, 1, "one read of the goals")
	require.Len(t, o.gotSales, 1, "one read of the sales")
}

// Review TGR-M13: with targets set, the team card is the members who have one, the furthest behind
// first, each against their own target; one with a target and no sale is shown first, not dropped.
// Without targets it is the best sellers.
func TestTeamCard_WithTargets_IsWhoIsBehind_WithoutIsTheBestSellers(t *testing.T) {
	t.Parallel()
	ids := []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7"}
	named := map[string]homefacts.MemberName{}
	for _, id := range ids {
		named[id] = homefacts.MemberName{PersonID: "p-" + id, Name: "N" + id}
	}
	o := &fakeOrders{offset: 330,
		sellers:     []homefacts.SellerSale{{MembershipID: "m7", SoldPaise: 9000}},
		goals:       map[string]int64{"m1": 1000, "m2": 1000, "m3": 1000, "m4": 1000, "m5": 1000, "m6": 1000},
		memberSales: map[string]int64{"m1": 900, "m2": 100, "m3": 500, "m4": 300, "m5": 700, "m7": 9000},
	}
	s := askWith(t, deps{o: o, id: &fakeIdentity{names: named}}, query.KindOwner, "orders.orders.read", "identity.users.view")
	var got []string
	for _, it := range s.Widgets.TeamPerformance.Items {
		got = append(got, it.PersonID)
		require.NotNil(t, it.TargetPaise, "every row is measured against its target")
	}
	require.Equal(t, []string{"p-m6", "p-m2", "p-m4", "p-m3", "p-m5"}, got, "no sale first, then the smallest share; top five")

	o2 := &fakeOrders{offset: 330, sellers: []homefacts.SellerSale{{MembershipID: "m7", SoldPaise: 9000}}, memberSales: map[string]int64{"m7": 9000}}
	s = askWith(t, deps{o: o2, id: &fakeIdentity{names: named}}, query.KindOwner, "orders.orders.read", "identity.users.view")
	require.Len(t, s.Widgets.TeamPerformance.Items, 1)
	require.Equal(t, "p-m7", s.Widgets.TeamPerformance.Items[0].PersonID)
	require.Nil(t, s.Widgets.TeamPerformance.Items[0].TargetPaise)
}

// Review TGR-I5: the Home reads the sales basis once, with the policy, and hands it to every
// sales fact, so one answer reads one basis.
func TestOwnerHome_EverySalesFactReadsThePolicysBasis(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, basis: "booked"}
	askWith(t, deps{o: o}, query.KindOwner, "orders.orders.read_all", "orders.orders.read", "identity.users.view")
	require.NotEmpty(t, o.gotBases)
	for _, b := range o.gotBases {
		require.Equal(t, "booked", b)
	}
}

func TestRepHome_TargetsToSet_FromDay25_IsOrdersCountForTheCallersReach(t *testing.T) {
	t.Parallel()
	mgr, a := "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	nodes, err := fakeTeam{a}.Subtree(t.Context(), tenantID, mgr)
	require.NoError(t, err)
	scope := leadscope.Resolve(leadscope.Input{MembershipID: mgr, Team: true}, nodes)
	reach := leadscope.ResolveReach(leadscope.ReachInput{MembershipID: mgr, Team: true}, nodes)
	ask := func(day int, bound bool) (query.Summary, *fakeTargets) {
		targets := &fakeTargets{toSet: 1}
		h := query.NewSummaryHandler(query.Deps{
			Orders: &fakeOrders{offset: 330}, Leads: &fakeLeads{}, Companies: fakeCompanies{}, Assigned: &fakeAssigned{}, Dispatch: &fakeDispatch{},
			Inventory: &fakeInventory{}, Reminders: &fakeReminders{}, Identity: &fakeIdentity{}, Targets: targets, People: &fakePeople{}, Tasks: &fakePeople{}, Layouts: &fakeLayouts{}, Board: &fakeBoard{}, Performance: &fakePerformance{},
			Now: func() time.Time { return time.Date(2026, 11, day, 5, 0, 0, 0, time.UTC) },
		})
		q := query.Query{
			TenantID: tenantID, MembershipID: mgr, Kind: query.KindRep, Has: has("orders.orders.read", "orders.targets.manage"), Scope: scope, Tier: "team",
		}
		if bound {
			q.TargetReach = func(context.Context) (leadscope.Reach, error) { return reach, nil }
		}
		s, err := h.Handle(t.Context(), q)
		require.NoError(t, err)
		return s, targets
	}
	s, targets := ask(24, true)
	require.Empty(t, s.Widgets.Today.Items, "not before day 25")
	require.Zero(t, targets.called.Load(), "nothing is counted before day 25")

	s, targets = ask(26, true)
	require.NotNil(t, s.Widgets.Today)
	require.Len(t, s.Widgets.Today.Items, 1)
	require.Equal(t, "targets_to_set", s.Widgets.Today.Items[0].Kind)
	require.EqualValues(t, 1, *s.Widgets.Today.Items[0].Subject.Items)
	require.Equal(t, []string{"2026-12"}, targets.asked, "next month")
	require.True(t, targets.reach[0].Covers(a, 50), "the caller's own reach")

	s, targets = ask(26, false)
	require.Empty(t, s.Widgets.Today.Items, "no reach bound, nobody to count")
	require.Zero(t, targets.called.Load())
}

// fakeTeam is a reporting tree: the member and the reports it names.
type fakeTeam []string

func (f fakeTeam) Subtree(_ context.Context, _ tenancy.ID, member string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: member}}
	for _, id := range f {
		out = append(out, hierarchy.Node{ID: id, Depth: 1})
	}
	return out, nil
}

func daysOf(from, n int, paise int64) []homefacts.DayIndexAmount {
	out := make([]homefacts.DayIndexAmount, 0, n)
	for i := range n {
		out = append(out, homefacts.DayIndexAmount{Day: from + i, Paise: paise})
	}
	return out
}

type fakePeople struct {
	day       homefacts.Workday
	decisions homefacts.PeopleDecisions
	toReview  int64
}

func (f *fakePeople) Workday(context.Context, tenancy.ID, string) (homefacts.Workday, error) {
	return f.day, nil
}

func (f *fakePeople) PendingDecisions(context.Context, tenancy.ID) (homefacts.PeopleDecisions, error) {
	return f.decisions, nil
}

func (f *fakePeople) ToReview(context.Context, tenancy.ID, string) (int64, error) {
	return f.toReview, nil
}

var allHomeKinds = []query.Kind{query.KindOwner, query.KindOffice, query.KindRep, query.KindAccounts}

func TestSummary_WorkdayWidgetForEveryRecorder(t *testing.T) {
	t.Parallel()
	people := &fakePeople{day: homefacts.Workday{
		State: "working", StartedAt: time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC), Late: true, ReportMode: "required",
	}}
	for _, kind := range allHomeKinds {
		w := askWith(t, deps{p: people}, kind, "people.attendance.record").Widgets.Workday
		require.NotNil(t, w, kind)
		require.Equal(t, "working", w.State)
		require.Equal(t, "2026-12-15T09:30:00+05:30", w.StartedAt)
		require.Empty(t, w.EndedAt)
		require.True(t, w.Late)
		require.Equal(t, "required", w.ReportMode)
	}
}

func TestSummary_TodayListsPeopleDecisionsOnlyWhenNonZero(t *testing.T) {
	t.Parallel()
	perms := []string{"people.leave.approve_all", "people.attendance.manage", "people.reports.review", "tasks.work_items.read"}
	people := &fakePeople{decisions: homefacts.PeopleDecisions{Leave: 2, Reports: 1}, toReview: 3}
	for _, kind := range allHomeKinds {
		got := askWith(t, deps{p: people}, kind, perms...).Widgets.Today
		require.NotNil(t, got, kind)
		counts := map[string]int64{}
		for _, row := range got.Items {
			counts[row.Kind] = *row.Subject.Items
		}
		require.Equal(t, map[string]int64{
			"leave_requests_to_decide": 2, "daily_reports_to_review": 1, "tasks_to_review": 3,
		}, counts, kind)
	}
}

func TestSummary_NoPeoplePermissionNoWidget(t *testing.T) {
	t.Parallel()
	people := &fakePeople{decisions: homefacts.PeopleDecisions{Leave: 2, Corrections: 1, Reports: 1}, toReview: 3}
	s := askWith(t, deps{p: people}, query.KindRep, "crm.leads.read")
	require.NotNil(t, s.Widgets.Workday, "the caller's own day")
	require.Empty(t, s.Widgets.Today.Items)
}
