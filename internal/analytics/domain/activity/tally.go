package activity

import (
	"cmp"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
)

// Counts is one member's activity on one day. Money is in paise.
type Counts struct {
	Calls            int64
	CallsConnected   int64
	LeadsTouched     int64
	Conversions      int64
	FollowupsDue     int64
	FollowupsOnTime  int64
	FollowupsLate    int64
	FollowupsMissed  int64
	Quotations       int64
	Orders           int64
	OrdersPaise      int64
	InvoicedPaise    int64
	CreditedPaise    int64
	CollectionsPaise int64
	NewCustomers     int64
	TasksCompleted   int64
}

// Merge adds o into c.
func (c *Counts) Merge(o Counts) {
	c.Calls += o.Calls
	c.CallsConnected += o.CallsConnected
	c.LeadsTouched += o.LeadsTouched
	c.Conversions += o.Conversions
	c.FollowupsDue += o.FollowupsDue
	c.FollowupsOnTime += o.FollowupsOnTime
	c.FollowupsLate += o.FollowupsLate
	c.FollowupsMissed += o.FollowupsMissed
	c.Quotations += o.Quotations
	c.Orders += o.Orders
	c.OrdersPaise += o.OrdersPaise
	c.InvoicedPaise += o.InvoicedPaise
	c.CreditedPaise += o.CreditedPaise
	c.CollectionsPaise += o.CollectionsPaise
	c.NewCustomers += o.NewCustomers
	c.TasksCompleted += o.TasksCompleted
}

// Day is a member's counts for one business day.
type Day struct {
	MemberID string
	Day      time.Time // date-only, UTC midnight
	Counts   Counts
}

// IsConnected reports whether a call outcome means the person was spoken to.
func IsConnected(outcome string) bool {
	switch outcome {
	case "connected", "interested", "not_interested", "callback_requested", "converted":
		return true
	}
	return false
}

type verdict int

const (
	pending verdict = iota
	onTime
	late
	missed
	notCounted
)

// followUpVerdict judges a follow-up by business days; a zero day means "did not happen".
func followUpVerdict(due, done, cancelled, today time.Time) verdict {
	switch {
	case !done.IsZero() && !done.After(due):
		return onTime
	case !done.IsZero():
		return late
	case !cancelled.IsZero() && cancelled.Before(due):
		return notCounted
	case !cancelled.IsZero() || today.After(due):
		return missed
	}
	return pending
}

type memberDay struct {
	member string
	day    time.Time
}

type reminder struct {
	assignee, reassignedTo  string
	due, rescheduledDue     time.Time
	reassigned, rescheduled int64 // instant of the latest change
	done, cancelled, exists bool
	doneAt, cancelledAt     time.Time
}

// Tally folds facts into counts for the business days in [from, to) (date-only values), at the
// company's offset from UTC, judging open follow-ups against today. Rows are by member, then day.
func Tally(facts []Fact, offsetMinutes int, from, to, today time.Time) []Day {
	return tally(facts, offsetMinutes, from, to, today, false)
}

// TallyCompany folds like [Tally] into the company's days (MemberID empty), money nobody is
// credited with included.
func TallyCompany(facts []Fact, offsetMinutes int, from, to, today time.Time) []Day {
	return tally(facts, offsetMinutes, from, to, today, true)
}

func tally(facts []Fact, offsetMinutes int, from, to, today time.Time, company bool) []Day {
	// sorted so that "latest" and "first" never depend on the order the facts were read in
	facts = slices.Clone(facts)
	slices.SortFunc(facts, func(a, b Fact) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key))
	})
	t := &tallier{
		offset: offsetMinutes, from: from, to: to, company: company,
		rows:      map[memberDay]*Counts{},
		touched:   map[memberDay]map[string]bool{},
		reminders: map[string]*reminder{},
		reopened:  map[string]bool{},
		dead:      map[string]bool{},
		noReceipt: map[string]bool{},
		seller:    map[string]string{},
		assigned:  map[string][]Fact{},
		paid:      map[string]Fact{},
		customer:  map[string]bool{},
	}
	// every correction is known before anything is counted
	for _, f := range facts {
		t.index(f)
	}
	for _, f := range facts {
		t.count(f)
	}
	for _, r := range t.reminders {
		t.followUp(r, today)
	}

	out := make([]Day, 0, len(t.rows))
	for k, c := range t.rows {
		out = append(out, Day{MemberID: k.member, Day: k.day, Counts: *c})
	}
	slices.SortFunc(out, func(a, b Day) int {
		return cmp.Or(cmp.Compare(a.MemberID, b.MemberID), a.Day.Compare(b.Day))
	})
	return out
}

type tallier struct {
	offset    int
	from, to  time.Time
	company   bool
	rows      map[memberDay]*Counts
	touched   map[memberDay]map[string]bool
	reminders map[string]*reminder
	reopened  map[string]bool   // booking keys undone
	dead      map[string]bool   // cancelled orders
	noReceipt map[string]bool   // cancelled receipts
	seller    map[string]string // order → seller of its latest booking
	assigned  map[string][]Fact // lead → assignments, oldest first
	paid      map[string]Fact   // cheque payment key → the paid fact
	customer  map[string]bool   // parties already invoiced once
}

func (t *tallier) reminder(id string) *reminder {
	if t.reminders[id] == nil {
		t.reminders[id] = &reminder{}
	}
	return t.reminders[id]
}

func (t *tallier) index(f Fact) {
	switch f.Kind {
	case KindReminder:
		r := t.reminder(f.RefID)
		r.exists, r.assignee, r.due = true, f.MemberID, f.At
	case KindReminderReassigned:
		if r := t.reminder(f.RefID); f.Amount >= r.reassigned {
			r.reassigned, r.reassignedTo = f.Amount, f.MemberID
		}
	case KindReminderRescheduled:
		if r := t.reminder(f.RefID); f.Amount >= r.rescheduled {
			r.rescheduled, r.rescheduledDue = f.Amount, f.At
		}
	case KindReminderDone:
		r := t.reminder(f.RefID)
		r.done, r.doneAt = true, f.At
	case KindReminderCancelled:
		r := t.reminder(f.RefID)
		r.cancelled, r.cancelledAt = true, f.At
	case KindOrderReopened:
		t.reopened[f.Key] = true
	case KindOrderCancelled:
		t.dead[f.RefID] = true
	case KindReceiptCancelled:
		t.noReceipt[f.Key] = true
	case KindOrderBooked:
		t.seller[f.RefID] = f.MemberID
	case KindAssigned:
		t.assigned[f.PartyID] = append(t.assigned[f.PartyID], f)
	case KindChequePaid:
		t.paid[f.Key] = f
	}
}

func (t *tallier) dayOf(at time.Time) time.Time { return expiry.BusinessDay(at, t.offset) }

func (t *tallier) add(member string, at time.Time, c Counts) {
	day := t.dayOf(at)
	if t.company {
		member = ""
	} else if member == "" {
		return
	}
	if day.Before(t.from) || !day.Before(t.to) {
		return
	}
	k := memberDay{member, day}
	if t.rows[k] == nil {
		t.rows[k] = &Counts{}
	}
	t.rows[k].Merge(c)
}

// touch counts a lead once per member and day.
func (t *tallier) touch(f Fact) {
	k := memberDay{f.MemberID, t.dayOf(f.At)}
	if t.touched[k] == nil {
		t.touched[k] = map[string]bool{}
	}
	if !t.touched[k][f.RefID] {
		t.touched[k][f.RefID] = true
		t.add(f.MemberID, f.At, Counts{LeadsTouched: 1})
	}
}

// creditee is who money counts for: the order's seller, else whoever held the customer's lead then.
func (t *tallier) creditee(orderID, partyID string, at time.Time) string {
	if m := t.seller[orderID]; m != "" {
		return m
	}
	member := ""
	for _, a := range t.assigned[partyID] {
		if a.At.After(at) {
			break
		}
		member = a.MemberID
	}
	return member
}

func (t *tallier) count(f Fact) {
	switch f.Kind {
	case KindCall:
		c := Counts{Calls: 1}
		if IsConnected(f.Detail) {
			c.CallsConnected = 1
		}
		t.add(f.MemberID, f.At, c)
		t.touch(f)
	case KindStageTouch:
		t.touch(f)
	case KindConverted:
		t.add(f.MemberID, f.At, Counts{Conversions: 1})
	case KindTaskDone:
		t.add(f.MemberID, f.At, Counts{TasksCompleted: 1})
	case KindQuotation:
		t.add(f.MemberID, f.At, Counts{Quotations: 1})
	case KindOrderBooked:
		if !t.reopened[f.Key] && !t.dead[f.RefID] {
			t.add(f.MemberID, f.At, Counts{Orders: 1, OrdersPaise: f.Amount})
		}
	case KindInvoice:
		t.invoice(f)
	case KindCreditNote:
		t.add(t.seller[f.RefID], f.At, Counts{CreditedPaise: f.Amount})
	case KindReceipt:
		if !t.noReceipt[f.Key] && f.Detail != DetailTransfer {
			t.add(t.creditee(f.RefID, f.PartyID, f.At), f.At, Counts{CollectionsPaise: f.Amount})
		}
	case KindChequePaid:
		t.add(t.creditee(f.RefID, "", f.At), f.At, Counts{CollectionsPaise: f.Amount})
	case KindChequeReturned:
		if p, ok := t.paid[f.Key]; ok {
			t.add(t.creditee(p.RefID, "", p.At), f.At, Counts{CollectionsPaise: -p.Amount})
		}
	}
}

// invoice counts the billing and, on a party's first one, a new customer.
func (t *tallier) invoice(f Fact) {
	c := Counts{InvoicedPaise: f.Amount}
	if f.PartyID != "" && !t.customer[f.PartyID] {
		t.customer[f.PartyID] = true
		c.NewCustomers = 1
	}
	t.add(t.seller[f.RefID], f.At, c)
}

func (t *tallier) followUp(r *reminder, today time.Time) {
	if !r.exists {
		return
	}
	member, due := r.assignee, r.due
	if r.reassignedTo != "" {
		member = r.reassignedTo
	}
	if !r.rescheduledDue.IsZero() {
		due = r.rescheduledDue
	}
	var done, cancelled time.Time
	if r.done {
		done = t.dayOf(r.doneAt)
	}
	if r.cancelled {
		cancelled = t.dayOf(r.cancelledAt)
	}
	c := Counts{FollowupsDue: 1}
	switch followUpVerdict(t.dayOf(due), done, cancelled, today) {
	case onTime:
		c.FollowupsOnTime = 1
	case late:
		c.FollowupsLate = 1
	case missed:
		c.FollowupsMissed = 1
	case notCounted:
		return
	case pending:
	}
	t.add(member, due, c)
}
