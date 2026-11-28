package query_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// The Home's list cards show the top rows of their list and the web links the rest ("View all"):
// every list is cut to one number, whatever the facts hold. The facts here hold twice that.
const surplus = 2 * query.HomeListRows

func TestHomeListRows_AreFew_AndTheSameForEveryList(t *testing.T) {
	t.Parallel()
	require.Equal(t, 3, query.HomeListRows, "the web's Home fits its lists at this many rows (owner decision 2026-11-28)")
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
		recv = append(recv, homefacts.ReceivableRow{InvoiceID: id, InvoiceNumber: id, CustomerLeadID: id, IssuedAt: due.AddDate(0, 0, -60)})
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
	require.Equal(t, []string{"b1", "b2", "b3"}, got)
}
