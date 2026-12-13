package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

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
