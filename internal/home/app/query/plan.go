package query

import "slices"

// The kinds of the "today" widget (web contract A-1).
const (
	todayChequesToDeposit = "cheques_to_deposit"
	todayChequeNotices    = "cheque_notices_due"
	todayChequesBounced   = "cheques_bounced"
	todayFollowUps        = "follow_ups_to_call"
	todayOrdersToPack     = "orders_to_pack"
	todayParcelsNeedNote  = "parcels_need_note"
	todayOverdueCollect   = "overdue_to_collect"
	todayBatchExpiring    = "batch_expiring"
	todayPermissions      = "permission_requests"
	// The discount and write-off requests the caller may decide (approvals design 2026-11-29): one
	// row per kind of request, each with its own count, beside the permission requests.
	todayDiscounts       = "discount_requests"
	todayWriteOffs       = "write_off_requests"
	todayLateDeliveries  = "late_deliveries"
	todayWaitInvoice     = "orders_wait_for_invoice"
	todayBatchesHeld     = "batches_held"
	todayInvoicesToRaise = "invoices_to_raise"
	todayRemindersToSend = "reminders_to_send"
	// todayTargetsToSet: from day 25, the members in scope who have no target for next month.
	todayTargetsToSet = "targets_to_set"

	todayLeaveToDecide       = "leave_requests_to_decide"
	todayCorrectionsToDecide = "attendance_corrections_to_decide"
	todayReportsToReview     = "daily_reports_to_review"
	todayTasksToReview       = "tasks_to_review"
)

// targetsToSetFromDay is the day of the month the Home starts asking for next month's targets.
const targetsToSetFromDay = 25

// todayGate is the permission each kind of "today" needs: its own app's read permission.
// The permission requests are not here: they follow the caller's approver queue
// ([Query.Approvals]), whose rules are more than a permission (review RG1-I2).
var todayGate = map[string]string{
	todayOrdersToPack: permOrdersRead, todayParcelsNeedNote: permDispatchRead,
	todayOverdueCollect: permPaymentsRead, todayBatchExpiring: permStockRead,
	todayLateDeliveries: permDispatchRead, todayWaitInvoice: permOrdersRead, todayBatchesHeld: permStockRead,
	todayInvoicesToRaise: permInvoicesRead, todayRemindersToSend: permPaymentsRead,
	todayTargetsToSet:     permTargetsManage,
	todayChequesToDeposit: permPaymentsRead, todayChequeNotices: permPaymentsRead, todayChequesBounced: permPaymentsRead,
}

// todayByKind is the kinds each Home lists, in the order it shows them.
// todayAnyGate is the kinds any one of several permissions opens: People's decisions have a team and a
// company tier.
var todayAnyGate = map[string][]string{
	todayLeaveToDecide:       {permLeaveApprove, permLeaveApproveAll},
	todayCorrectionsToDecide: {permAttendanceManage, permAttendanceManageAll},
	todayReportsToReview:     {permReportsReview, permReportsReadAll},
	todayTasksToReview:       {permTasksRead},
}

// peopleToday is the decisions on people's work: every Home lists them, each only with its permission.
var peopleToday = []string{todayLeaveToDecide, todayCorrectionsToDecide, todayReportsToReview, todayTasksToReview}

var todayByKind = map[Kind][]string{
	KindOwner: {
		todayWaitInvoice, todayOverdueCollect, todayChequesToDeposit, todayChequeNotices, todayChequesBounced, todayLateDeliveries,
		todayBatchExpiring, todayPermissions, todayDiscounts, todayWriteOffs, todayTargetsToSet,
	},
	KindOffice:   {todayOrdersToPack, todayParcelsNeedNote, todayLateDeliveries, todayBatchExpiring, todayBatchesHeld, todayWaitInvoice},
	KindRep:      {todayFollowUps, todayTargetsToSet},
	KindAccounts: {todayChequesToDeposit, todayChequeNotices, todayInvoicesToRaise, todayRemindersToSend},
}

// todayKinds is the kinds of this Home the caller may see.
func todayKinds(q Query) []string {
	var out []string
	// listed first, so they lead their tier (today_order.go)
	kinds := slices.Concat(peopleToday, todayByKind[q.Kind])
	for _, k := range kinds {
		if todayOpen(q, k) {
			out = append(out, k)
		}
	}
	return out
}

// isApprovalToday reports whether a "today" kind is one of the approver queue's (gated by the queue,
// not by a permission).
func todayOpen(q Query, k string) bool {
	if k == todayFollowUps { // the caller's own reminders
		return true
	}
	if isApprovalToday(k) {
		return q.decides()
	}
	if perms, ok := todayAnyGate[k]; ok {
		return anyOf(q.Has, perms...)
	}
	return q.Has(todayGate[k])
}

func isApprovalToday(k string) bool {
	return k == todayPermissions || k == todayDiscounts || k == todayWriteOffs
}

func anyOf(has func(string) bool, perms ...string) bool {
	for _, p := range perms {
		if has(p) {
			return true
		}
	}
	return false
}

// needs is which facts the wanted widgets share between them: each is read once, with the
// most rows any widget asks of it.
type needs struct {
	stateCounts      bool // the month's orders by state
	stateCountsToday bool // today's orders by state
	queueStates      []string
	queueRows        int
	recent           int
	receivables      bool
	receivableRows   int
	collected        bool
	payments         int
	topProducts      int
	dispatchRoad     int
	dispatchWaiting  int
	stockPerKind     int
	agenda           bool
	agendaRows       int
	approvalRows     int
	sellerRows       int
	members          bool
	goals            bool // the targets set inside the caller's scope (the goal, the team meters)
	teamSales        bool // what each member in scope sold (the team card against the targets)
	salesByDay       bool // the month and the one before, day by day (the owner's pace)
	ownTarget        bool // the caller's own target and sales
	nextTargets      bool // the members still without next month's target ("today": targets to set)
	cheques          bool // the cheque register's counters and first rows
	workday          bool // the caller's attendance and report today
	decisions        bool // People's items waiting for the caller
	tasksToReview    bool
}

// leadScoped reports whether any needed fact reads inside the caller's lead scope (the
// orders facts and the dispatch notes, which follow their orders); the stock alerts, the
// caller's own reminders, the approvals and the member count do not.
func (n needs) leadScoped() bool {
	return n.stateCounts || n.stateCountsToday || len(n.queueStates) > 0 || n.recent > 0 || n.receivables ||
		n.collected || n.payments > 0 || n.topProducts > 0 || n.sellerRows > 0 || n.dispatchRoad > 0 || n.dispatchWaiting > 0 ||
		n.salesByDay || n.cheques
}

// targetNeeds is what the widgets measured against targets read: the members' goals, the month
// day by day, and the caller's own target and sales.
func (n *needs) targetNeeds(w wanted) {
	n.goals = w.teamPerf || w.salesTarget
	n.teamSales = w.teamPerf
	n.salesByDay = w.salesTarget
	n.ownTarget = w.target
	n.nextTargets = slices.Contains(w.today, todayTargetsToSet)
}

func (n *needs) queues(rows int, states ...string) {
	n.queueRows = max(n.queueRows, rows)
	for _, s := range states {
		if !slices.Contains(n.queueStates, s) {
			n.queueStates = append(n.queueStates, s)
		}
	}
}

func (n *needs) receivable(rows int) {
	n.receivables = true
	n.receivableRows = max(n.receivableRows, rows)
}

func (n *needs) remind(rows int) {
	n.agenda = true
	n.agendaRows = max(n.agendaRows, rows)
}

// peopleNeeds marks what a "today" kind about other people's items reads.
func (n *needs) peopleNeeds(kind string) {
	switch kind {
	case todayLeaveToDecide, todayCorrectionsToDecide, todayReportsToReview:
		n.decisions = true
	case todayTasksToReview:
		n.tasksToReview = true
	}
}

// needs is the facts the wanted widgets, the campus stations and the "today" kinds read.
func (w wanted) needs() needs {
	var n needs
	n.stateCounts = w.ordersMonth
	n.recent = pick(w.myOrders, HomeListRows)
	n.collected = w.collections
	n.payments = pick(w.activity, HomeListRows)
	n.topProducts = pick(w.topProducts, topProductRows)
	n.dispatchRoad = pick(w.onTheRoad, HomeListRows)
	n.stockPerKind = pick(w.stockAlerts, HomeListRows)
	n.approvalRows = pick(w.approvals, HomeListRows)
	n.sellerRows = pick(w.teamPerf, teamRows)
	n.targetNeeds(w)
	n.workday = w.workday
	if w.followUps || w.nextVisit {
		n.remind(HomeListRows)
	}
	if w.ordersMonth || w.invoices || w.packing {
		n.queues(1, orderStatePacked)
	}
	if w.invoices {
		n.queues(HomeListRows, orderStatePacked)
	}
	if w.packing {
		n.queues(1, orderStateConfirmed)
	}
	if w.paymentsAge {
		n.receivable(0)
	}
	w.chequeNeeds(&n)
	if w.reminders {
		n.receivable(HomeListRows)
	}
	if w.campus {
		w.campusNeeds(&n)
	}
	for _, kind := range w.today {
		n.peopleNeeds(kind)
		switch kind {
		case todayFollowUps:
			n.remind(1)
		case todayOrdersToPack:
			n.queues(1, orderStateConfirmed)
		case todayParcelsNeedNote:
			n.dispatchWaiting = max(n.dispatchWaiting, 1)
		case todayOverdueCollect, todayRemindersToSend:
			n.receivable(1)
		case todayBatchExpiring, todayBatchesHeld:
			n.stockPerKind = max(n.stockPerKind, 1)
		case todayPermissions, todayDiscounts, todayWriteOffs:
			n.approvalRows = max(n.approvalRows, 1)
		case todayLateDeliveries:
			n.dispatchRoad = max(n.dispatchRoad, 1)
		case todayWaitInvoice, todayInvoicesToRaise:
			n.queues(1, orderStatePacked)
		}
	}
	return n
}

// chequeNeeds is whether the register's counters are read: by the widget, or by either cheque kind of "today".
func (w wanted) chequeNeeds(n *needs) {
	n.cheques = w.cheques || slices.Contains(w.today, todayChequesToDeposit) || slices.Contains(w.today, todayChequeNotices) ||
		slices.Contains(w.today, todayChequesBounced)
}

// campusNeeds adds what the stations and peeks the caller may open read.
func (w wanted) campusNeeds(n *needs) {
	if w.has(permLeadsRead) {
		n.remind(0)
	}
	if w.has(permOrdersRead) {
		n.queues(1, orderStateConfirmed, orderStatePacked, orderStateInvoiced, orderStateDispatching)
		n.stateCountsToday = true
	}
	if w.has(permStockRead) {
		n.stockPerKind = max(n.stockPerKind, 1)
	}
	if w.has(permDispatchRead) {
		n.dispatchRoad = max(n.dispatchRoad, vanRows)
		n.dispatchWaiting = max(n.dispatchWaiting, peekRows)
	}
	if w.has(permUsersView) {
		n.members = true
	}
	if w.has(permPaymentsRead) {
		n.receivable(peekRows)
		n.collected = true
	}
}

func pick(on bool, n int) int {
	if on {
		return n
	}
	return 0
}
