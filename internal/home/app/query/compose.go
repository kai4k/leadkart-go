package query

import (
	"cmp"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
)

const (
	periodLayout        = "2006-01"
	flagOver24h         = "over_24h"
	orderStateCancelled = "cancelled"
	orderStateComplete  = "complete"
	orderStateConfirmed = "confirmed"
	orderStatePacked    = "packed"

	invoiceQueueRows = 4
	myOrdersRows     = 4
	reminderRows     = 4
	activityRows     = 6
	kindPayment      = "payment_received"
)

// orderStateRank is the order's lifecycle, the order its states are listed in.
var orderStateRank = map[string]int{
	"quotation_draft": 0, "quotation_approved": 1, "token_paid": 2, orderStateConfirmed: 3,
	orderStatePacked: 4, "invoiced": 5, "dispatched": 6, "delivered": 7, orderStateComplete: 8,
}

// wanted is which widgets the kind shows AND the caller may see.
type wanted struct {
	ordersMonth, myOrders, invoices, paymentsAge, collections, reminders, activity, packing bool
}

func (h SummaryHandler) widgetsFor(q Query) wanted {
	owner, office, rep, accounts := q.Kind == KindOwner, q.Kind == KindOffice, q.Kind == KindRep, q.Kind == KindAccounts
	return wanted{
		ordersMonth: owner && q.Has(permOrdersReadAll),
		myOrders:    rep && q.Has(permOrdersRead),
		invoices:    accounts && q.Has(permInvoicesRead),
		paymentsAge: (owner || accounts) && q.Has(permPaymentsRead),
		collections: accounts && q.Has(permPaymentsRead),
		reminders:   accounts && q.Has(permPaymentsRead),
		activity:    owner && q.Has(permUsersView),
		packing:     office && q.Has(permOrdersRead) && q.Has(permStockRead),
	}
}

// needs is which facts the wanted widgets share between them: each is read once.
type needs struct {
	stateCounts    bool
	queueStates    []string
	queueRows      int
	recent         int
	receivables    bool
	receivableRows int
	collected      bool
	payments       int
}

func (w wanted) needs() needs {
	n := needs{
		stateCounts: w.ordersMonth,
		recent:      pick(w.myOrders, myOrdersRows),
		receivables: w.paymentsAge || w.reminders,
		collected:   w.collections,
		payments:    pick(w.activity, activityRows),
	}
	n.receivableRows = pick(w.reminders, reminderRows)
	n.queueRows = 1 // the counts only
	if w.invoices {
		n.queueRows = invoiceQueueRows
	}
	if w.ordersMonth || w.invoices || w.packing {
		n.queueStates = append(n.queueStates, orderStatePacked)
	}
	if w.packing {
		n.queueStates = append(n.queueStates, orderStateConfirmed)
	}
	return n
}

func pick(on bool, n int) int {
	if on {
		return n
	}
	return 0
}

// compose builds each wanted widget from what was gathered.
func (h SummaryHandler) compose(w *Widgets, want wanted, clk clock, g gathered, names map[string]homefacts.LeadName) {
	if want.ordersMonth {
		w.OrdersMonth = ordersMonth(clk, g)
	}
	if want.myOrders {
		w.MyOrders = myOrders(g.recent, names)
	}
	if want.invoices {
		w.InvoicesToRaise = invoicesToRaise(clk, g.queues[orderStatePacked], names)
	}
	if want.paymentsAge {
		w.PaymentsAge = paymentsAge(g.recv)
	}
	if want.collections {
		w.Collections = collections(clk, g.collected)
	}
	if want.reminders {
		w.PaymentReminders = paymentReminders(clk, g.recv, names)
	}
	if want.activity {
		w.RecentActivity = recentActivity(clk, g.payments, names)
	}
	if want.packing {
		w.PackingProgress = packingProgress(g.queues)
	}
}

func ordersMonth(clk clock, g gathered) *OrdersMonth {
	byState := make([]StateCount, 0, len(g.stateCounts))
	var total, complete int64
	for _, c := range g.stateCounts {
		if c.State == orderStateCancelled || c.Count == 0 {
			continue
		}
		byState = append(byState, StateCount{State: c.State, Count: c.Count})
		total += c.Count
		if c.State == orderStateComplete {
			complete = c.Count
		}
	}
	slices.SortFunc(byState, func(a, b StateCount) int { return cmp.Compare(orderStateRank[a.State], orderStateRank[b.State]) })
	return &OrdersMonth{
		Period: clk.monthStart.Format(periodLayout), Total: total, ByState: byState,
		Open: total - complete, WaitingOver24hForInvoice: g.queues[orderStatePacked].OverCutoff,
	}
}

func myOrders(rows []homefacts.OrderRow, names map[string]homefacts.LeadName) *MyOrders {
	out := &MyOrders{Items: make([]OrderLine, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, OrderLine{ID: r.ID, Name: names[r.CustomerLeadID].Name, TotalPaise: r.TotalPaise, State: r.State})
	}
	return out
}

func invoicesToRaise(clk clock, w homefacts.WaitingOrders, names map[string]homefacts.LeadName) *InvoicesToRaise {
	cutoff := clk.started.AddDate(0, 0, -1)
	out := &InvoicesToRaise{Count: w.Total, Items: make([]InvoiceToRaise, 0, len(w.Oldest))}
	for _, r := range w.Oldest {
		n := names[r.CustomerLeadID]
		it := InvoiceToRaise{ID: r.ID, Name: n.Name, Place: n.City, Items: r.Items, AmountPaise: r.TotalPaise}
		if r.At.Before(cutoff) {
			it.Flag = new(flagOver24h)
		}
		out.Items = append(out.Items, it)
	}
	return out
}

// paymentsAge reads what is owed. The buckets are the age of the invoice since it was
// issued; "overdue" is past the company's default credit terms (the only due date Go has).
func paymentsAge(rc homefacts.Receivables) *PaymentsAge {
	return &PaymentsAge{
		ToCollectPaise: rc.ToCollectPaise, OverduePaise: rc.OverduePaise, CustomersOver30: rc.CustomersOver30,
		Buckets: []Bucket{
			{ID: "0-15", Paise: rc.Buckets.D0to15}, {ID: "16-30", Paise: rc.Buckets.D16to30},
			{ID: "31-60", Paise: rc.Buckets.D31to60}, {ID: "60+", Paise: rc.Buckets.Over60},
		},
	}
}

// collections lays the seven business days out oldest first; a day with nothing is 0.
func collections(clk clock, got []homefacts.DayAmount) *Collections {
	byDay := make(map[string]int64, len(got))
	for _, d := range got {
		byDay[d.Date] = d.Paise
	}
	out := &Collections{Days: make([]Collection, 0, 7)}
	for i := range 7 {
		date := clk.weekStart.AddDate(0, 0, i).Format(time.DateOnly)
		paise := byDay[date]
		out.Days = append(out.Days, Collection{Date: date, Paise: paise})
		out.WeekPaise += paise
		if i == 6 {
			out.TodayPaise = paise
		}
	}
	return out
}

// paymentReminders lists the overdue invoices, oldest first: due is issued plus the default
// terms (business time), days is how many whole days past it.
func paymentReminders(clk clock, rc homefacts.Receivables, names map[string]homefacts.LeadName) *PaymentReminders {
	out := &PaymentReminders{Count: rc.OverdueInvoices, Items: make([]PaymentReminder, 0, len(rc.Oldest))}
	for _, r := range rc.Oldest {
		due := r.IssuedAt.In(clk.loc).AddDate(0, 0, clk.policy.CreditTermsDays)
		out.Items = append(out.Items, PaymentReminder{
			ID: r.InvoiceID, Ref: r.InvoiceNumber, Name: names[r.CustomerLeadID].Name,
			Due: due.Format(time.DateOnly), Days: int64(clk.started.Sub(due).Hours() / 24), AmountPaise: r.OutstandingPaise,
		})
	}
	return out
}

func recentActivity(clk clock, payments []homefacts.PaymentRow, names map[string]homefacts.LeadName) *RecentActivity {
	out := &RecentActivity{Items: make([]Activity, 0, len(payments))}
	for _, p := range payments {
		out.Items = append(out.Items, Activity{
			ID: p.ID, Kind: kindPayment, At: p.At.In(clk.loc).Format(time.RFC3339),
			Subject: Subject{Name: names[p.CustomerLeadID].Name}, AmountPaise: new(p.AmountPaise),
		})
	}
	return out
}

// packingProgress counts the orders to pack and the ones packed. Go packs an order whole,
// so there is no per-order progress to list.
func packingProgress(queues map[string]homefacts.WaitingOrders) *PackingProgress {
	packed, toPack := queues[orderStatePacked].Total, queues[orderStateConfirmed].Total
	return &PackingProgress{Packed: packed, Total: packed + toPack, Items: []PackingOrder{}}
}
