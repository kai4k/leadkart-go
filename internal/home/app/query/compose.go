package query

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
)

const (
	periodLayout          = "2006-01"
	orderStateCancelled   = "cancelled"
	orderStateComplete    = "complete"
	orderStateConfirmed   = "confirmed"
	orderStatePacked      = "packed"
	orderStateInvoiced    = "invoiced"
	orderStateDispatching = "dispatching"
	vanRows               = 8
	peekRows              = 3

	topProductRows = 5
	teamRows       = 5
	kindPayment    = "payment_received"
	kindPermission = "permission"
	tierTeam       = "team"
)

// HomeListRows is how many rows a Home list card shows: the top of its list, the rest one click away
// ("View all" in the web). One number for every list (approvals, activity, on the road, stock alerts,
// follow-ups, my orders, invoices to raise, payment reminders), so the web's Home fits its screen at
// the cap (owner decision 2026-11-28). The bar cards (top products, team) and the campus peeks are not
// lists of rows and keep their own sizes.
const HomeListRows = 2

// head is the first n of a list: what a Home list card keeps of the rows the shared facts read.
func head[T any](s []T, n int) []T {
	return s[:min(len(s), n)]
}

// orderStateRank is the order's lifecycle, the order its states are listed in.
var orderStateRank = map[string]int{
	"quotation_draft": 0, "quotation_approved": 1, "token_paid": 2, orderStateConfirmed: 3,
	orderStatePacked: 4, "invoiced": 5, orderStateDispatching: 6, "dispatched": 7, "delivered": 8, orderStateComplete: 9,
}

// wanted is which widgets the kind shows AND the caller may see.
type wanted struct {
	ordersMonth, myOrders, invoices, paymentsAge, collections, reminders, activity, packing bool
	// cheques is the accounts widget of the cheque register's counters.
	cheques                                   bool
	onTheRoad, stockAlerts, topProducts       bool
	followUps, nextVisit, approvals, teamPerf bool
	campus                                    bool
	// salesTarget is the owner's sales against the month's goal; target the rep's own.
	salesTarget, target bool
	// today are the kinds of "today" the caller may see on this Home, in the order shown.
	today   []string
	workday bool // "Your day": whoever records attendance, on every Home
	has     func(string) bool
	kind    Kind
}

// widgetsFor is which widgets this Home shows AND the caller may see: each Home lists its
// own, and a widget needs the permission of its own app.
func (h SummaryHandler) widgetsFor(q Query) wanted {
	w := wanted{has: q.Has, kind: q.Kind, today: todayKinds(q), workday: true}
	switch q.Kind {
	case KindOwner:
		w.ownerWidgets(q.Has)
		// The approvals follow the caller's approver queue exactly (review RG1-I2).
		w.approvals = q.decides()
	case KindOffice:
		w.officeWidgets(q.Has)
	case KindRep:
		w.repWidgets()
		// A member who has a team (the Sales Manager, the Team Lead) sees how it does: the
		// numbers of the members under them, inside the same orders scope.
		w.teamPerf = q.Tier == tierTeam && q.Has(permUsersView) && q.Has(permOrdersRead)
	case KindAccounts:
		w.accountsWidgets(q.Has)
	}
	return w
}

func (w *wanted) ownerWidgets(has func(string) bool) {
	w.campus = anyOf(has, permLeadsRead, permOrdersRead, permStockRead, permDispatchRead, permUsersView, permPaymentsRead)
	w.ordersMonth = has(permOrdersReadAll)
	w.paymentsAge = has(permPaymentsRead)
	// The activity is the payments received; the team numbers are orders data named by
	// identity (review RG1-I1): each follows the permission of the list it summarises.
	w.activity = has(permPaymentsRead)
	w.teamPerf = has(permUsersView) && has(permOrdersRead)
	w.topProducts = has(permCatalogRead) && has(permOrdersReadAll)
	w.salesTarget = has(permOrdersReadAll)
}

func (w *wanted) officeWidgets(has func(string) bool) {
	w.campus = anyOf(has, permLeadsRead, permOrdersRead, permStockRead, permDispatchRead, permUsersView, permPaymentsRead)
	w.packing = has(permOrdersRead) && has(permStockRead)
	w.onTheRoad = has(permDispatchRead)
	w.stockAlerts = has(permStockRead)
}

// repWidgets are all the caller's own figures: no permission hides them (permissions only widen).
func (w *wanted) repWidgets() {
	w.myOrders, w.followUps, w.nextVisit, w.target = true, true, true, true
}

func (w *wanted) accountsWidgets(has func(string) bool) {
	w.invoices = has(permInvoicesRead)
	w.paymentsAge = has(permPaymentsRead)
	w.collections = has(permPaymentsRead)
	w.reminders = has(permPaymentsRead)
	w.cheques = has(permPaymentsRead)
}

// compose builds each wanted widget from what was gathered.
func (h SummaryHandler) compose(w *Widgets, want wanted, clk clock, g gathered, nm resolved) {
	if want.workday {
		w.Workday = workdayWidget(clk, g.workday)
	}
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
	if want.cheques {
		w.Cheques = chequesWidget(g.cheques)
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
	composeTargets(w, want, clk, g, nm)
	if want.campus {
		w.Campus = campus(want, clk, g, nm)
	}
	if len(want.today) > 0 {
		w.Today = today(want, clk, g, nm)
	}
}

func workdayWidget(clk clock, d homefacts.Workday) *Workday {
	at := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.In(clk.loc).Format(time.RFC3339)
	}
	return &Workday{
		State: d.State, StartedAt: at(d.StartedAt), EndedAt: at(d.EndedAt), WorkedMinutes: d.WorkedMinutes,
		Late: d.Late, ReportState: d.ReportState, ReportMode: d.ReportMode,
	}
}

func followUps(clk clock, a homefacts.Agenda) *FollowUps {
	rows := head(a.Rows, HomeListRows)
	out := &FollowUps{Count: a.DueToday, Items: make([]FollowUpItem, 0, len(rows))}
	for _, r := range rows {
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

// approvals lists the requests waiting for the caller: permission requests, discount overrides and
// write-offs, the oldest first across all three.
func approvals(clk clock, a homefacts.Approvals) *Approvals {
	oldest := head(a.Oldest, HomeListRows)
	out := &Approvals{Count: a.Count, CountCapped: a.CountCapped, Items: make([]ApprovalItem, 0, len(oldest))}
	for i, r := range oldest {
		if i == 0 {
			out.OldestAt = r.CreatedAt.In(clk.loc).Format(time.RFC3339)
		}
		out.Items = append(out.Items, approvalItem(r))
	}
	return out
}

// composeTargets builds the widgets that measure sales against targets.
func composeTargets(w *Widgets, want wanted, clk clock, g gathered, nm resolved) {
	if want.teamPerf {
		w.TeamPerformance = teamPerformance(clk, g.sellers, g.goals, nm)
	}
	if want.salesTarget {
		w.SalesTarget = salesTarget(clk, g)
	}
	if want.target {
		w.Target = ownTarget(clk, g)
	}
}

// teamRowsOf is who the team card shows. Once targets are set in the scope, it is the members
// who have one, the furthest behind first (the smallest share of their target sold; the card's
// purpose is "who needs a push"), each measured against their own target, so one card never
// mixes two scales; a member with a target and no sale is the first shown, not left out. With
// no target set it is the best sellers of the month (each measured against the best).
func teamRowsOf(sellers []homefacts.SellerSale, t targetFacts) []homefacts.SellerSale {
	if len(t.goals) == 0 || t.teamSales == nil {
		return sellers
	}
	rows := make([]homefacts.SellerSale, 0, len(t.goals))
	for m := range t.goals {
		rows = append(rows, homefacts.SellerSale{MembershipID: m, SoldPaise: t.teamSales[m]})
	}
	share := func(s homefacts.SellerSale) float64 {
		if goal := t.goals[s.MembershipID]; goal > 0 {
			return float64(s.SoldPaise) / float64(goal)
		}
		return math.Inf(1) // a zero target is met: never "behind"
	}
	slices.SortFunc(rows, func(a, b homefacts.SellerSale) int {
		return cmp.Or(cmp.Compare(share(a), share(b)), cmp.Compare(a.MembershipID, b.MembershipID))
	})
	return rows[:min(len(rows), teamRows)]
}

// teamPerformance is what each member sold this month, with the member's target when one is
// set. A seller whose name does not resolve is left out.
func teamPerformance(clk clock, sales []homefacts.SellerSale, goals map[string]int64, nm resolved) *TeamPerformance {
	out := &TeamPerformance{Period: clk.period.fromDay.Format(periodLayout), Items: make([]TeamMember, 0, len(sales))}
	for _, s := range sales {
		if m, ok := nm.members[s.MembershipID]; ok {
			item := TeamMember{PersonID: m.PersonID, Name: m.Name, SoldPaise: s.SoldPaise}
			if goal, has := goals[s.MembershipID]; has {
				item.TargetPaise = &goal
			}
			out.Items = append(out.Items, item)
		}
	}
	return out
}

func approvalItem(r homefacts.PendingRequest) ApprovalItem {
	item := ApprovalItem{ID: r.ID, Kind: kindPermission, RequesterName: r.RequesterName, Ref: r.Ref}
	switch r.Kind {
	case homefacts.ApprovalKindDiscountOverride:
		item.Kind = r.Kind
		item.DetailPct, item.LimitPct = new(float64(r.DetailBps)/100), new(float64(r.LimitBps)/100)
	case homefacts.ApprovalKindWriteOff:
		item.Kind = r.Kind
		item.AmountPaise = new(r.AmountPaise)
	case homefacts.ApprovalKindEmailChange:
		item.Kind = r.Kind
	}
	return item
}

// salesTarget is the month so far against the goal: what had been sold at the end of each
// business day (cumulative), what last month had sold by the same day, and the sum of the
// targets set inside the caller's scope (absent while none is set).
func salesTarget(clk clock, g gathered) *SalesTarget {
	win := clk.period
	last := clk.today
	if win.toDay.Before(last) {
		last = win.toDay
	}
	day, days := daysBetween(win.targetDay, last)+1, daysBetween(win.targetDay, win.toDay)+1
	prevDays := daysBetween(win.prevDay, win.targetDay)
	byDay := make(map[int]int64, len(g.byDay))
	for _, d := range g.byDay {
		byDay[d.Day] += d.Paise
	}
	out := &SalesTarget{Period: clk.period.fromDay.Format(periodLayout), Day: day, Days: days, Series: make([]int64, 0, day)}
	var run, prev int64
	for i := range min(prevDays, day) {
		prev += byDay[i]
	}
	out.PreviousPacePaise = prev
	for i := range day {
		run += byDay[prevDays+i]
		out.Series = append(out.Series, run)
	}
	out.SoldPaise = run
	if len(g.goals) > 0 {
		var goal int64
		for _, v := range g.goals {
			goal += v
		}
		out.GoalPaise = &goal
	}
	return out
}

// ownTarget is the caller's own month against their own target: absent when none is set.
func ownTarget(clk clock, g gathered) *Target {
	if g.ownGoal == nil {
		return nil
	}
	return &Target{
		Period: clk.period.fromDay.Format(periodLayout), SoldPaise: g.ownSold, TargetPaise: *g.ownGoal,
		DaysLeft: max(0, daysBetween(clk.today, clk.period.toDay)),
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
		Period: clk.period.fromDay.Format(periodLayout), Total: total, ByState: byState,
		Open: total - complete, WaitingOver24hForInvoice: g.queues[orderStatePacked].OverCutoff,
	}
}

func myOrders(all []homefacts.OrderRow, nm resolved) *MyOrders {
	rows := head(all, HomeListRows)
	out := &MyOrders{Items: make([]OrderLine, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, OrderLine{ID: r.ID, Ref: r.Number, Name: nm.lead(r.CustomerLeadID).Name, TotalPaise: r.TotalPaise, State: r.State})
	}
	return out
}

func invoicesToRaise(clk clock, w homefacts.WaitingOrders, nm resolved) *InvoicesToRaise {
	oldest := head(w.Oldest, HomeListRows)
	out := &InvoicesToRaise{Count: w.Total, Items: make([]InvoiceToRaise, 0, len(oldest))}
	for _, r := range oldest {
		n := nm.lead(r.CustomerLeadID)
		it := InvoiceToRaise{ID: r.ID, Ref: r.Number, Name: n.Name, Place: n.City, Items: r.Items, AmountPaise: r.TotalPaise}
		if r.At.Before(clk.cutoff) {
			it.Flag = new(flagOver24h)
		}
		out.Items = append(out.Items, it)
	}
	return out
}

// paymentsAge reads what is owed. The buckets are days past each invoice's stored due date
// (not_due, 1-30, 31-60, 61-90, 90+); "overdue" is every past-due bucket.
func paymentsAge(rc homefacts.Receivables) *PaymentsAge {
	return &PaymentsAge{
		ToCollectPaise: rc.ToCollectPaise, OverduePaise: rc.OverduePaise, CustomersOver30: rc.CustomersOver30,
		Buckets: []Bucket{
			{ID: "not_due", Paise: rc.Buckets.NotDue}, {ID: "1-30", Paise: rc.Buckets.D1to30},
			{ID: "31-60", Paise: rc.Buckets.D31to60}, {ID: "61-90", Paise: rc.Buckets.D61to90}, {ID: "90+", Paise: rc.Buckets.Over90},
		},
	}
}

// chequesWidget is the four counters of the cheque register, each a count and the paise behind it.
func chequesWidget(c homefacts.Cheques) *Cheques {
	tot := func(t homefacts.ChequeTotal) ChequeTotal { return ChequeTotal{Count: t.Count, Paise: t.Paise} }
	return &Cheques{ToDeposit: tot(c.ToDeposit), PostDated7d: tot(c.PostDated7d), InClearing: tot(c.InClearing), BouncedOpen: tot(c.BouncedOpen)}
}

// collections lays the seven business days out oldest first; a day with nothing is 0.
func collections(clk clock, got []homefacts.DayAmount) *Collections {
	byDay := make(map[string]int64, len(got))
	for _, d := range got {
		byDay[d.Date] = d.Paise
	}
	days := daysBetween(clk.collFrom, clk.collTo) + 1
	out := &Collections{Days: make([]Collection, 0, days), TodayPaise: byDay[clk.today.Format(time.DateOnly)]}
	for i := range days {
		date := clk.collFrom.AddDate(0, 0, i).Format(time.DateOnly)
		out.Days = append(out.Days, Collection{Date: date, Paise: byDay[date]})
		out.WeekPaise += byDay[date]
	}
	return out
}

// paymentReminders lists the overdue invoices, longest overdue first: due is the stored due
// date, days is how many whole days past it.
func paymentReminders(clk clock, rc homefacts.Receivables, nm resolved) *PaymentReminders {
	oldest := head(rc.Oldest, HomeListRows)
	out := &PaymentReminders{Count: rc.OverdueInvoices, Items: make([]PaymentReminder, 0, len(oldest))}
	for _, r := range oldest {
		out.Items = append(out.Items, PaymentReminder{
			ID: r.InvoiceID, Ref: r.InvoiceNumber, Name: nm.lead(r.CustomerLeadID).Name,
			Due: r.DueOn.Format(time.DateOnly), Days: daysOverdue(clk, r.DueOn), AmountPaise: r.OutstandingPaise,
		})
	}
	return out
}

func recentActivity(clk clock, all []homefacts.PaymentRow, nm resolved) *RecentActivity {
	payments := head(all, HomeListRows)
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

// onTheRoad names each consignment on the road by the customer lead the note carries.
func onTheRoad(clk clock, all []homefacts.Consignment, nm resolved) *OnTheRoad {
	road := head(all, HomeListRows)
	out := &OnTheRoad{Items: make([]RoadItem, 0, len(road))}
	for _, c := range road {
		lead := nm.lead(c.CustomerLeadID)
		it := RoadItem{ID: c.ID, Ref: c.Docket, Name: lead.Name, City: lead.City, LateDays: lateDays(clk.started, c.ExpectedAt)}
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
	today := clk.today
	items := head(a.Items, HomeListRows)
	out := &StockAlerts{Items: make([]Row, 0, len(items))}
	for _, it := range items {
		row := Row{ID: it.BatchID, Kind: it.Kind, Subject: Subject{Product: it.ProductName, Batch: it.BatchNumber, Boxes: new(it.Quantity)}}
		switch it.Kind {
		case homefacts.AlertBatchExpiring:
			row.Flag, row.Subject.Days = new(flagExpiring), new(int64(it.Expiry.Sub(today).Hours()/24))
		case homefacts.AlertBatchExpired:
			row.Flag, row.Subject.Days = new(flagExpired), new(int64(today.Sub(it.Expiry).Hours()/24))
		case homefacts.AlertLowStock:
			row.ID, row.Flag = it.ProductID, new(flagLow)
			row.Subject.Items = new(it.ReorderLevel)
		case homefacts.AlertBatchHeld:
			row.Flag = new(flagHeld)
		}
		out.Items = append(out.Items, row)
	}
	return out
}

// topProducts is the month's best sellers as bars, best first; a product the catalogue no
// longer names cannot be labelled and is left out.
func topProducts(clk clock, sales []homefacts.ProductSale, nm resolved) *TopProducts {
	out := &TopProducts{Period: clk.period.fromDay.Format(periodLayout), Items: make([]Bar, 0, len(sales))}
	for _, s := range sales {
		if label, ok := nm.products[s.ProductID]; ok {
			out.Items = append(out.Items, Bar{ID: s.ProductID, Label: label, ValuePaise: s.SoldPaise})
		}
	}
	return out
}
