package query

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
)

// campus is the overview: one station per app the caller may open, the vans on the road,
// today's orders and a peek card per station that has one. Every number is read from the facts
// of the app the station stands for; a station the caller may not open is absent.
//
// What a station counts, in the words of the contract's queue: waiting is how many parcels
// stand in front of it, over_24h the amber ones, late the red ones; attention is the part of
// the count that needs someone now.
//
//	leads     the caller's reminders due by the end of today; amber: over a day late
//	orders    orders to pack, to invoice and to send; amber: waiting over a day
//	stock     batches expiring, expired or held and products low; red: the expired ones
//	dispatch  notes waiting to be sent; amber: waiting over a day; red: on the road past due
//	team      the company's active members (no queue)
//	payments  invoices past the default credit terms; waiting is every open invoice
func campus(w wanted, clk clock, g gathered, nm resolved) *Campus {
	c := &Campus{Stations: []Station{}}
	if w.has(permLeadsRead) {
		a := g.agenda
		c.Stations = append(c.Stations, Station{
			Key: "leads", Count: a.DueToday, Attention: a.OverdueOver24h,
			Queue: StationQueue{Waiting: a.DueToday, Over24h: a.OverdueOver24h},
		})
	}
	if w.has(permOrdersRead) {
		var total, over int64
		for _, state := range []string{orderStateConfirmed, orderStatePacked, orderStateInvoiced, orderStateDispatching} {
			total += g.queues[state].Total
			over += g.queues[state].OverCutoff
		}
		c.Stations = append(c.Stations, Station{Key: "orders", Count: total, Attention: over, Queue: StationQueue{Waiting: total, Over24h: over}})
		c.OrdersInToday = new(ordersPlaced(g.todayCounts))
	}
	if w.has(permStockRead) {
		t := g.stock.Totals
		count := t[homefacts.AlertBatchExpiring] + t[homefacts.AlertBatchExpired] + t[homefacts.AlertLowStock] + t[homefacts.AlertBatchHeld]
		c.Stations = append(c.Stations, Station{
			Key: "stock", Count: count, Attention: t[homefacts.AlertBatchExpired] + t[homefacts.AlertBatchHeld],
			Queue: StationQueue{Waiting: count, Late: t[homefacts.AlertBatchExpired]},
		})
	}
	if w.has(permDispatchRead) {
		d := g.dispatch
		c.Stations = append(c.Stations, Station{
			Key: "dispatch", Count: d.ToSend, Attention: d.ToSendOver + d.Late,
			Queue: StationQueue{Waiting: d.ToSend, Over24h: d.ToSendOver, Late: d.Late},
		})
		c.Vans = vans(clk, g.dispatch.Road, nm)
		c.Peeks.Dispatch = dispatchPeek(g.dispatch, nm)
	}
	if w.has(permUsersView) {
		c.Stations = append(c.Stations, Station{Key: "team", Count: g.members})
	}
	if w.has(permPaymentsRead) {
		rc := g.recv
		c.Stations = append(c.Stations, Station{
			Key: "payments", Count: rc.OverdueInvoices, Attention: rc.OverdueInvoices, AmountPaise: new(rc.ToCollectPaise),
			Queue: StationQueue{Waiting: rc.OpenInvoices, Late: rc.OverdueInvoices},
		})
		c.Peeks.Payments = paymentsPeek(clk, g, nm)
	}
	return c
}

// ordersPlaced counts the orders placed in the window, the cancelled ones left out.
func ordersPlaced(counts []homefacts.StateCount) int64 {
	var n int64
	for _, c := range counts {
		if c.State != orderStateCancelled {
			n += c.Count
		}
	}
	return n
}

// vans are the consignments on the road, the late ones first.
func vans(clk clock, road []homefacts.Consignment, nm resolved) []Van {
	out := make([]Van, 0, len(road))
	for _, c := range road {
		out = append(out, Van{
			ID: c.ID, Ref: c.Docket, City: nm.lead(c.CustomerLeadID).City, LateDays: lateDays(clk.started, c.ExpectedAt),
		})
	}
	return out
}

// receivableRef is the record an overdue receivable row opens: an invoice (no document kind on the wire)
// or an opening receivable (`opening`, preflight M4).
func receivableRef(r homefacts.ReceivableRow) (id, documentKind string) {
	if r.OpeningReceivableID != "" {
		return r.OpeningReceivableID, "opening"
	}
	return r.InvoiceID, ""
}

// daysOverdue is how many whole days past its stored due date an invoice is (both are calendar dates).
func daysOverdue(clk clock, due time.Time) int64 {
	return int64(clk.today.Sub(due).Hours() / 24)
}

func paymentsPeek(clk clock, g gathered, nm resolved) *PaymentsPeek {
	rows := make([]PeekRow, 0, len(g.recv.Oldest))
	for _, r := range g.recv.Oldest {
		id, kind := receivableRef(r)
		rows = append(rows, PeekRow{
			ID: id, DocumentKind: kind, Name: nm.lead(r.CustomerLeadID).Name, Ref: r.InvoiceNumber,
			Days: new(daysOverdue(clk, r.DueOn)), AmountPaise: new(r.OutstandingPaise),
		})
	}
	var today int64
	if n := len(g.collected); n > 0 && g.collected[n-1].Date == clk.dayStart.Format(time.DateOnly) {
		today = g.collected[n-1].Paise
	}
	return &PaymentsPeek{
		AmountPaise: g.recv.ToCollectPaise, OverduePaise: g.recv.OverduePaise, OverdueCustomers: g.recv.OverdueCustomers,
		CameInTodayPaise: today, Rows: rows,
	}
}

// dispatchPeek is the dispatch card: the notes waiting to be sent and the late ones on the
// road. Go has no pickup schedule, so there is no pickup time or carrier on the card.
func dispatchPeek(d homefacts.DispatchState, nm resolved) *DispatchPeek {
	rows := make([]PeekRow, 0, len(d.Waiting))
	for _, c := range d.Waiting {
		lead := nm.lead(c.CustomerLeadID)
		rows = append(rows, PeekRow{ID: c.ID, Name: lead.Name, Place: lead.City, Items: new(nm.orders[c.OrderID].Items)})
	}
	return &DispatchPeek{ToSend: d.ToSend, Late: d.Late, Rows: rows}
}

// today lists what needs doing today: one row per kind of the Home the caller may see and that
// has something to do, carrying the first record and how many there are (subject.items). The rows come
// most urgent first (sortTodayByUrgency): the web shows the first five and opens the rest in a sheet.
func today(w wanted, clk clock, g gathered, nm resolved) *Today {
	out := &Today{Items: []Row{}}
	for _, kind := range w.today {
		if row, ok := todayRow(kind, clk, g, nm); ok {
			out.Items = append(out.Items, row)
		}
	}
	sortTodayByUrgency(out.Items)
	out.Count = int64(len(out.Items))
	return out
}

// todayBuilders turn one kind of "today" into its row (the first record and how many there
// are); a kind with nothing to do answers false. Keyed, so a new kind is one entry.
var todayBuilders = map[string]func(kind string, clk clock, g gathered, nm resolved) (Row, bool){
	todayFollowUps: followUpRow,
	todayLeaveToDecide: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return countRow(kind, g.decisions.Leave)
	},
	todayCorrectionsToDecide: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return countRow(kind, g.decisions.Corrections)
	},
	todayReportsToReview: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return countRow(kind, g.decisions.Reports)
	},
	todayTasksToReview: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return countRow(kind, g.toReview)
	},
	todayOrdersToPack: func(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
		return queueRow(kind, g.queues[orderStateConfirmed], clk, nm)
	},
	todayWaitInvoice: func(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
		return queueRow(kind, g.queues[orderStatePacked], clk, nm)
	},
	todayInvoicesToRaise: func(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
		return queueRow(kind, g.queues[orderStatePacked], clk, nm)
	},
	todayParcelsNeedNote: parcelRow,
	todayOverdueCollect:  overdueRow,
	todayRemindersToSend: overdueRow,
	todayLateDeliveries:  lateDeliveryRow,
	todayBatchExpiring: func(kind string, clk clock, g gathered, _ resolved) (Row, bool) {
		return stockRow(kind, homefacts.AlertBatchExpiring, flagExpiring, clk, g)
	},
	todayBatchesHeld: func(kind string, clk clock, g gathered, _ resolved) (Row, bool) {
		return stockRow(kind, homefacts.AlertBatchHeld, flagHeld, clk, g)
	},
	todayPermissions: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return approvalKindRow(kind, "", g)
	},
	todayDiscounts: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return approvalKindRow(kind, homefacts.ApprovalKindDiscountOverride, g)
	},
	todayWriteOffs: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return approvalKindRow(kind, homefacts.ApprovalKindWriteOff, g)
	},
	todayTargetsToSet: func(kind string, _ clock, g gathered, _ resolved) (Row, bool) {
		return countRow(kind, g.toSet)
	},
	todayChequesToDeposit: chequeToDepositRow,
	todayChequeNotices:    chequeNoticeRow,
	todayChequesBounced:   chequeBouncedRow,
}

// chequeBouncedRow is the owner's "cheques bounced": the open bounced cheque with the latest date, how many
// bounced cheques are still open and what they add up to. A count is neutral: no flag (the notices row is
// the one with a deadline).
func chequeBouncedRow(kind string, _ clock, g gathered, nm resolved) (Row, bool) {
	c := g.cheques
	if c.BouncedOpen.Count == 0 || c.LatestBounced == nil {
		return Row{}, false
	}
	f := c.LatestBounced
	return Row{ID: f.ID, Kind: kind, AmountPaise: new(c.BouncedOpen.Paise), Subject: Subject{
		Name: nm.lead(f.CustomerLeadID).Name, Ref: f.Number, Place: f.DraweeBank, Items: new(c.BouncedOpen.Count),
	}}, true
}

// chequeToDepositRow is the in-hand cheque that has waited longest since its date and how many are due to
// deposit. Amber ("late") once its date is more than 2 days past; red ("overdue") within 7 days of going
// stale (a cheque is valid three months from its date).
func chequeToDepositRow(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
	c := g.cheques
	if c.ToDeposit.Count == 0 || c.FirstToDeposit == nil {
		return Row{}, false
	}
	f := c.FirstToDeposit
	waited := int64(clk.today.Sub(f.ChequeDate).Hours() / 24)
	row := Row{ID: f.ID, Kind: kind, AmountPaise: new(c.ToDeposit.Paise), Subject: Subject{
		Name: nm.lead(f.CustomerLeadID).Name, Ref: f.Number, Place: f.DraweeBank, Days: new(waited), Items: new(c.ToDeposit.Count),
	}}
	switch {
	case f.StaleOn.Sub(clk.today) <= 7*24*time.Hour:
		row.Flag = new(flagOverdue)
	case waited > 2:
		row.Flag = new(flagLate)
	}
	return row, true
}

// chequeNoticeRow is the bounced cheque whose Section 138 demand notice has waited longest and how many
// wait. Subject.days is how many days are left to send it (negative once the 30 days have passed); red
// ("overdue") when it is past, amber ("late") within 5 days.
func chequeNoticeRow(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
	c := g.cheques
	if c.NoticesDue == 0 || c.FirstNoticeDue == nil {
		return Row{}, false
	}
	f := c.FirstNoticeDue
	left := int64(f.NoticeDueBy.Sub(clk.today).Hours() / 24)
	row := Row{ID: f.ChequeID, Kind: kind, Subject: Subject{Name: nm.lead(f.CustomerLeadID).Name, Ref: f.Number, Days: new(left), Items: new(c.NoticesDue)}}
	switch {
	case left < 0:
		row.Flag = new(flagOverdue)
	case left <= 5:
		row.Flag = new(flagLate)
	}
	return row, true
}

// countRow is a row that only says how many there are.
func countRow(kind string, n int64) (Row, bool) {
	if n == 0 {
		return Row{}, false
	}
	return Row{ID: kind, Kind: kind, Subject: Subject{Items: &n}}, true
}

func todayRow(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
	build, ok := todayBuilders[kind]
	if !ok {
		return Row{}, false
	}
	return build(kind, clk, g, nm)
}

func followUpRow(kind string, clk clock, g gathered, _ resolved) (Row, bool) {
	a := g.agenda
	if a.DueToday == 0 || len(a.Rows) == 0 {
		return Row{}, false
	}
	r := a.Rows[0]
	row := Row{ID: r.ID, Kind: kind, Subject: Subject{Name: r.LeadName, Place: r.City, At: r.DueAt.In(clk.loc).Format(time.RFC3339), Items: new(a.DueToday)}}
	if r.DueAt.Before(clk.started) {
		row.Flag = new(flagLate)
	}
	return row, true
}

func parcelRow(kind string, _ clock, g gathered, nm resolved) (Row, bool) {
	if g.dispatch.ToSend == 0 || len(g.dispatch.Waiting) == 0 {
		return Row{}, false
	}
	c := g.dispatch.Waiting[0]
	return Row{ID: c.ID, Kind: kind, Subject: Subject{
		Name: nm.lead(c.CustomerLeadID).Name, Carrier: c.Carrier, Items: new(g.dispatch.ToSend),
	}}, true
}

func overdueRow(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
	rc := g.recv
	if rc.OverdueInvoices == 0 || len(rc.Oldest) == 0 {
		return Row{}, false
	}
	r := rc.Oldest[0]
	id, doc := receivableRef(r)
	return Row{ID: id, DocumentKind: doc, Kind: kind, Flag: new(flagOverdue), AmountPaise: new(rc.OverduePaise), Subject: Subject{
		Name: nm.lead(r.CustomerLeadID).Name, Ref: r.InvoiceNumber, Days: new(daysOverdue(clk, r.DueOn)), Items: new(rc.OverdueInvoices),
	}}, true
}

func lateDeliveryRow(kind string, clk clock, g gathered, nm resolved) (Row, bool) {
	if g.dispatch.Late == 0 || len(g.dispatch.Road) == 0 {
		return Row{}, false
	}
	c := g.dispatch.Road[0]
	lead := nm.lead(c.CustomerLeadID)
	return Row{ID: c.ID, Kind: kind, Flag: new(flagLate), Subject: Subject{
		Name: lead.Name, Place: lead.City, Days: new(lateDays(clk.started, c.ExpectedAt)), Items: new(g.dispatch.Late),
	}}, true
}

// approvalKindRow is the "today" row of one kind of request the caller may decide (approvalKind ""
// is a permission request): its longest-waiting request's requester and document, and how many of
// that kind wait. Each kind counts only itself (the counts were one sum before the approvals design).
func approvalKindRow(kind, approvalKind string, g gathered) (Row, bool) {
	k, ok := g.approvals.ByKind[approvalKind]
	if !ok || k.Count == 0 {
		return Row{}, false
	}
	return Row{ID: k.Oldest.ID, Kind: kind, Subject: Subject{Name: k.Oldest.RequesterName, Ref: k.Oldest.Ref, Items: new(k.Count)}}, true
}

// queueRow is the row of an order queue: its oldest order, how long it has waited, how many wait.
func queueRow(kind string, q homefacts.WaitingOrders, clk clock, nm resolved) (Row, bool) {
	if q.Total == 0 || len(q.Oldest) == 0 {
		return Row{}, false
	}
	o := q.Oldest[0]
	row := Row{ID: o.ID, Kind: kind, Subject: Subject{
		Name: nm.lead(o.CustomerLeadID).Name, Ref: o.Number, Minutes: new(int64(clk.started.Sub(o.At).Minutes())), Items: new(q.Total),
	}}
	if o.At.Before(clk.cutoff) {
		row.Flag = new(flagOver24h)
	}
	return row, true
}

// stockRow is the row of a stock alert kind: its first batch and how many there are.
func stockRow(kind, alert, flag string, clk clock, g gathered) (Row, bool) {
	total := g.stock.Totals[alert]
	if total == 0 {
		return Row{}, false
	}
	for _, it := range g.stock.Items {
		if it.Kind != alert {
			continue
		}
		row := Row{ID: it.BatchID, Kind: kind, Flag: new(flag), Subject: Subject{Product: it.ProductName, Batch: it.BatchNumber, Items: new(total)}}
		if alert == homefacts.AlertBatchExpiring {
			row.Subject.Days = new(int64(it.Expiry.Sub(clk.today).Hours() / 24))
		}
		return row, true
	}
	return Row{}, false
}
