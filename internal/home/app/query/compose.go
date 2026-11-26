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
	topProductRows   = 5
	roadRows         = 8
	stockPerKind     = 3
	followUpRows     = 3
	approvalRows     = 5
	teamRows         = 5
	kindPayment      = "payment_received"
	kindPermission   = "permission"
)

// orderStateRank is the order's lifecycle, the order its states are listed in.
var orderStateRank = map[string]int{
	"quotation_draft": 0, "quotation_approved": 1, "token_paid": 2, orderStateConfirmed: 3,
	orderStatePacked: 4, "invoiced": 5, "dispatched": 6, "delivered": 7, orderStateComplete: 8,
}

// wanted is which widgets the kind shows AND the caller may see.
type wanted struct {
	ordersMonth, myOrders, invoices, paymentsAge, collections, reminders, activity, packing bool
	onTheRoad, stockAlerts, topProducts                                                     bool
	followUps, nextVisit, approvals, teamPerf                                               bool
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
		onTheRoad:   office && q.Has(permDispatchRead),
		stockAlerts: office && q.Has(permStockRead),
		topProducts: owner && q.Has(permCatalogRead) && q.Has(permOrdersReadAll),
		followUps:   rep && q.Has(permLeadsRead),
		nextVisit:   rep && q.Has(permLeadsRead),
		approvals:   owner && q.Has(permRolesApprove),
		teamPerf:    owner && q.Has(permUsersView),
	}
}

// needs is which facts the wanted widgets share between them: each is read once.
type needs struct {
	stateCounts     bool
	queueStates     []string
	queueRows       int
	recent          int
	receivables     bool
	receivableRows  int
	collected       bool
	payments        int
	topProducts     int
	dispatchRoad    int
	dispatchWaiting int
	stockPerKind    int
	agendaRows      int
	approvalRows    int
	sellerRows      int
}

func (w wanted) needs() needs {
	n := needs{
		stateCounts:  w.ordersMonth,
		recent:       pick(w.myOrders, myOrdersRows),
		receivables:  w.paymentsAge || w.reminders,
		collected:    w.collections,
		payments:     pick(w.activity, activityRows),
		topProducts:  pick(w.topProducts, topProductRows),
		dispatchRoad: pick(w.onTheRoad, roadRows),
		stockPerKind: pick(w.stockAlerts, stockPerKind),
		agendaRows:   pick(w.followUps || w.nextVisit, followUpRows),
		approvalRows: pick(w.approvals, approvalRows),
		sellerRows:   pick(w.teamPerf, teamRows),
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
func (h SummaryHandler) compose(w *Widgets, want wanted, clk clock, g gathered, nm resolved) {
	if want.ordersMonth {
		w.OrdersMonth = ordersMonth(clk, g)
	}
	if want.myOrders {
		w.MyOrders = myOrders(g.recent, nm)
	}
	if want.invoices {
		w.InvoicesToRaise = invoicesToRaise(clk, g.queues[orderStatePacked], nm)
	}
	if want.paymentsAge {
		w.PaymentsAge = paymentsAge(g.recv)
	}
	if want.collections {
		w.Collections = collections(clk, g.collected)
	}
	if want.reminders {
		w.PaymentReminders = paymentReminders(clk, g.recv, nm)
	}
	if want.activity {
		w.RecentActivity = recentActivity(clk, g.payments, nm)
	}
	if want.packing {
		w.PackingProgress = packingProgress(g.queues)
	}
	if want.onTheRoad {
		w.OnTheRoad = onTheRoad(clk, g.dispatch.Road, nm)
	}
	if want.stockAlerts {
		w.StockAlerts = stockAlerts(clk, g.stock)
	}
	if want.topProducts {
		w.TopProducts = topProducts(clk, g.topSales, nm)
	}
	if want.followUps {
		w.FollowUps = followUps(clk, g.agenda)
	}
	if want.nextVisit && g.agenda.Next != nil {
		w.NextVisit = nextVisit(clk, *g.agenda.Next)
	}
	if want.approvals {
		w.Approvals = approvals(clk, g.approvals)
	}
	if want.teamPerf {
		w.TeamPerformance = teamPerformance(clk, g.sellers, nm)
	}
}

func followUps(clk clock, a homefacts.Agenda) *FollowUps {
	out := &FollowUps{Count: a.DueToday, Items: make([]FollowUpItem, 0, len(a.Rows))}
	for _, r := range a.Rows {
		out.Items = append(out.Items, FollowUpItem{
			ID: r.ID, Name: r.LeadName, At: r.DueAt.In(clk.loc).Format(time.RFC3339), Stage: r.Stage, Temperature: r.Temperature,
		})
	}
	return out
}

func nextVisit(clk clock, r homefacts.Reminder) *NextVisit {
	return &NextVisit{
		ID: r.ID, Name: r.LeadName, Area: r.Area, City: r.City, At: r.DueAt.In(clk.loc).Format(time.RFC3339), Note: r.Note, LeadID: r.LeadID,
	}
}

// approvals lists the permission requests waiting for the caller; Go has no discount or
// write-off approvals, so permission is the only kind.
func approvals(clk clock, a homefacts.Approvals) *Approvals {
	out := &Approvals{Count: a.Count, Items: make([]ApprovalItem, 0, len(a.Oldest))}
	for i, r := range a.Oldest {
		if i == 0 {
			out.OldestAt = r.CreatedAt.In(clk.loc).Format(time.RFC3339)
		}
		out.Items = append(out.Items, ApprovalItem{ID: r.ID, Kind: kindPermission, RequesterName: r.RequesterName})
	}
	return out
}

// teamPerformance is what each member sold this month; Go stores no targets, so none is sent.
// A seller whose name does not resolve is left out.
func teamPerformance(clk clock, sales []homefacts.SellerSale, nm resolved) *TeamPerformance {
	out := &TeamPerformance{Period: clk.monthStart.Format(periodLayout), Items: make([]TeamMember, 0, len(sales))}
	for _, s := range sales {
		if m, ok := nm.members[s.MembershipID]; ok {
			out.Items = append(out.Items, TeamMember{PersonID: m.PersonID, Name: m.Name, SoldPaise: s.SoldPaise})
		}
	}
	return out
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

func myOrders(rows []homefacts.OrderRow, nm resolved) *MyOrders {
	out := &MyOrders{Items: make([]OrderLine, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, OrderLine{ID: r.ID, Name: nm.lead(r.CustomerLeadID).Name, TotalPaise: r.TotalPaise, State: r.State})
	}
	return out
}

func invoicesToRaise(clk clock, w homefacts.WaitingOrders, nm resolved) *InvoicesToRaise {
	cutoff := clk.started.AddDate(0, 0, -1)
	out := &InvoicesToRaise{Count: w.Total, Items: make([]InvoiceToRaise, 0, len(w.Oldest))}
	for _, r := range w.Oldest {
		n := nm.lead(r.CustomerLeadID)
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
func paymentReminders(clk clock, rc homefacts.Receivables, nm resolved) *PaymentReminders {
	out := &PaymentReminders{Count: rc.OverdueInvoices, Items: make([]PaymentReminder, 0, len(rc.Oldest))}
	for _, r := range rc.Oldest {
		due := r.IssuedAt.In(clk.loc).AddDate(0, 0, clk.policy.CreditTermsDays)
		out.Items = append(out.Items, PaymentReminder{
			ID: r.InvoiceID, Ref: r.InvoiceNumber, Name: nm.lead(r.CustomerLeadID).Name,
			Due: due.Format(time.DateOnly), Days: int64(clk.started.Sub(due).Hours() / 24), AmountPaise: r.OutstandingPaise,
		})
	}
	return out
}

func recentActivity(clk clock, payments []homefacts.PaymentRow, nm resolved) *RecentActivity {
	out := &RecentActivity{Items: make([]Activity, 0, len(payments))}
	for _, p := range payments {
		out.Items = append(out.Items, Activity{
			ID: p.ID, Kind: kindPayment, At: p.At.In(clk.loc).Format(time.RFC3339),
			Subject: Subject{Name: nm.lead(p.CustomerLeadID).Name}, AmountPaise: new(p.AmountPaise),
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

// lateDays is how many whole days a consignment is past its expected delivery (0 when it
// is not, or has no date).
func lateDays(now, expected time.Time) int64 {
	if expected.IsZero() || !expected.Before(now) {
		return 0
	}
	return int64(now.Sub(expected).Hours() / 24)
}

// onTheRoad names each consignment on the road by the customer of its order.
func onTheRoad(clk clock, road []homefacts.Consignment, nm resolved) *OnTheRoad {
	out := &OnTheRoad{Items: make([]RoadItem, 0, len(road))}
	for _, c := range road {
		lead := nm.lead(nm.orderLead[c.OrderID])
		it := RoadItem{ID: c.ID, Name: lead.Name, City: lead.City, LateDays: lateDays(clk.started, c.ExpectedAt)}
		if !c.ExpectedAt.IsZero() {
			it.ETA = c.ExpectedAt.In(clk.loc).Format(time.DateOnly)
		}
		out.Items = append(out.Items, it)
	}
	return out
}

// stockAlerts turns the alerts into rows: a batch row's id is the batch, a low-stock row's the
// product; Days is the days left to the printed expiry (or past it, for an expired batch).
func stockAlerts(clk clock, a homefacts.StockAlerts) *StockAlerts {
	today := time.Date(clk.dayStart.Year(), clk.dayStart.Month(), clk.dayStart.Day(), 0, 0, 0, 0, time.UTC)
	out := &StockAlerts{Items: make([]Row, 0, len(a.Items))}
	for _, it := range a.Items {
		row := Row{ID: it.BatchID, Kind: it.Kind, Subject: Subject{Product: it.ProductName, Batch: it.BatchNumber}}
		switch it.Kind {
		case homefacts.AlertBatchExpiring:
			row.Flag, row.Subject.Days = new("expiring"), new(int64(it.Expiry.Sub(today).Hours()/24))
		case homefacts.AlertBatchExpired:
			row.Flag, row.Subject.Days = new("expired"), new(int64(today.Sub(it.Expiry).Hours()/24))
		case homefacts.AlertLowStock:
			row.ID, row.Flag = it.ProductID, new("low")
		case homefacts.AlertBatchHeld:
			row.Flag = new("held")
		}
		out.Items = append(out.Items, row)
	}
	return out
}

// topProducts is the month's best sellers as bars, best first; a product the catalogue no
// longer names cannot be labelled and is left out.
func topProducts(clk clock, sales []homefacts.ProductSale, nm resolved) *TopProducts {
	out := &TopProducts{Period: clk.monthStart.Format(periodLayout), Items: make([]Bar, 0, len(sales))}
	for _, s := range sales {
		if label, ok := nm.products[s.ProductID]; ok {
			out.Items = append(out.Items, Bar{ID: s.ProductID, Label: label, ValuePaise: s.SoldPaise})
		}
	}
	return out
}
