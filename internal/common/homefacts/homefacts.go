// Package homefacts is the read contract of the Home summary (web contract A-1): the
// small, plain facts each module can state about its own data for the Home screen.
//
// The Home composes facts from several modules, and a module may not read another's
// schema (CLAUDE.md rule 2) nor import it (rule 1). So the value types live here, in
// neutral ground; the ports that read them are the Home's own (internal/home/app/query,
// design 2026-12-12 §4.9). Each owning module answers the ones about its own tables in its
// own adapters, binding nothing but this package. The composition root hands the
// implementations to the Home.
//
// Every method is read-only, takes the tenant explicitly and answers inside one tenant
// transaction, so RLS binds as well as the statement's own tenant filter.
package homefacts

import (
	"time"
)

// LeadRestriction limits a read to records on a set of leads: the caller's lead scope
// (ADR 0075, 0076) turned into ids by the Home, once per request. Restricted false is
// the whole company and LeadIDs is ignored; Restricted true with no ids reaches nothing.
type LeadRestriction struct {
	Restricted bool
	LeadIDs    []string
}

// StateCount is how many orders stand in one state.
type StateCount struct {
	State string
	Count int64
}

// OrderRow is one order as a Home row shows it. Customer names are not here: the
// order knows its customer lead, CRM knows the name (the Home's ContactReader port).
type OrderRow struct {
	ID string
	// Number is the order's human number as people say it (SO-0412).
	Number         string
	CustomerLeadID string
	State          string
	TotalPaise     int64
	Items          int64
	// At is when the order reached the stage the list is about (packed for the
	// invoice queue, placed for the recent list).
	At time.Time
}

// WaitingOrders is a queue of orders that stand in one state: how many there are in
// all, how many have waited longer than the cut-off, and the oldest few.
type WaitingOrders struct {
	Total      int64
	OverCutoff int64
	Oldest     []OrderRow
}

// BusinessPolicy is the part of the company's commerce policy the Home reads: the
// business-day offset from UTC (the clock "today" and "this month" run on), the
// default credit terms (the only due date Go knows: per-customer terms do not exist),
// and the sales basis (targets.basis: "billed" or "booked"), read once per Home and
// handed to every sales fact so one answer reads one basis.
type BusinessPolicy struct {
	OffsetMinutes   int
	CreditTermsDays int
	Basis           string
}

// ReceivableBuckets is how many paise are owed, by whole days past the invoice's due date:
// not yet due, 1-30, 31-60, 61-90 and over 90.
type ReceivableBuckets struct{ NotDue, D1to30, D31to60, D61to90, Over90 int64 }

// ReceivableRow is one receivable that is past its due date: an invoice (InvoiceID) or an opening
// receivable from the old books (OpeningReceivableID, preflight M4); exactly one is set.
type ReceivableRow struct {
	InvoiceID           string
	OpeningReceivableID string
	InvoiceNumber       string
	CustomerLeadID      string
	// DueOn is the invoice's stored due date (a UTC-midnight calendar date).
	DueOn time.Time
	// OutstandingPaise is what is still owed on it (an opening's after its customer's opening credits).
	OutstandingPaise int64
}

// Receivables is what customers owe, read from the denormalised outstanding projection
// (never a scan of every invoice): the total, what is past the default terms, the
// ageing, and the oldest overdue invoices.
type Receivables struct {
	ToCollectPaise   int64
	OverduePaise     int64
	Buckets          ReceivableBuckets
	OpenInvoices     int64
	OverdueInvoices  int64
	OverdueCustomers int64
	CustomersOver30  int64
	Oldest           []ReceivableRow
}

// ChequeTotal is how many cheques and how many paise they add up to.
type ChequeTotal struct{ Count, Paise int64 }

// ChequeRow is the first cheque of a list, as a Home row shows it.
type ChequeRow struct {
	ID             string
	CustomerLeadID string
	Number         string
	DraweeBank     string
	// ChequeDate is the date on the cheque; StaleOn is when it stops being presentable (three months on).
	ChequeDate  time.Time
	StaleOn     time.Time
	AmountPaise int64
}

// NoticeRow is the first bounced cheque whose Section 138 demand notice has not gone out.
type NoticeRow struct {
	ChequeID       string
	CustomerLeadID string
	Number         string
	// NoticeDueBy is the day the notice must go out by: the bank's return memo plus 30 days.
	NoticeDueBy time.Time
}

// Cheques is what the cheque register states for the Home: the four counters of the accounts
// widget and the two "today" lists. Each is read from a partial index (never a scan of the register).
type Cheques struct {
	// ToDeposit are cheques in hand whose date has arrived; PostDated7d are in hand and dated within
	// the next 7 days; InClearing are at the bank; BouncedOpen came back and are not yet re-presented,
	// handed back or settled.
	ToDeposit, PostDated7d, InClearing, BouncedOpen ChequeTotal
	// FirstToDeposit is the in-hand cheque that has waited longest since its date (nil when none).
	FirstToDeposit *ChequeRow
	// NoticesDue counts the bounced cheques with a Section 138 reason and no demand notice yet.
	NoticesDue     int64
	FirstNoticeDue *NoticeRow
	// LatestBounced is the open bounced cheque with the latest date (nil when none): the owner Home's
	// "cheques bounced" row.
	LatestBounced *ChequeRow
}

// DayAmount is what came in on one business day (date is YYYY-MM-DD).
type DayAmount struct {
	Date  string
	Paise int64
}

// PaymentRow is one payment received.
type PaymentRow struct {
	ID             string
	CustomerLeadID string
	AmountPaise    int64
	At             time.Time
}

// ProductSale is what one product sold for in a window (quantity times sale price).
type ProductSale struct {
	ProductID string
	SoldPaise int64
}

// SellerSale is what one team member's orders sold for in a window.
type SellerSale struct {
	MembershipID string
	SoldPaise    int64
}

// MemberRestriction limits a read to a set of members (the caller's scope). All is the whole
// company and Members is ignored; All false with no members reaches nobody.
type MemberRestriction struct {
	All     bool
	Members []string
}

// DayIndexAmount is what was sold on one business day, counted in days from the window start.
type DayIndexAmount struct {
	Day   int
	Paise int64
}

// Consignment is one consignment note as a Home row shows it. The note carries its own
// customer lead (the order's, fixed when the note is made), so a row is named without a
// read of the order; the order is read only for its size ([OrdersFacts.Customers]).
type Consignment struct {
	ID             string
	OrderID        string
	CustomerLeadID string
	Carrier        string
	Docket         string
	Boxes          int64
	ExpectedAt     time.Time // zero when no delivery date was given
	DispatchedAt   time.Time // zero while it has not left
	CreatedAt      time.Time
}

// DispatchState is the open work of Dispatch: what waits to be sent and what is on the road.
type DispatchState struct {
	// ToSend are the notes not yet handed to the carrier; ToSendOver is how many of them
	// have waited longer than the cut-off.
	ToSend, ToSendOver int64
	// OnRoad are the notes dispatched and not yet delivered; Late is how many of those are
	// past their expected delivery date.
	OnRoad, Late int64
	// Road is the on-the-road notes, the latest-expected first (the late ones lead); Waiting
	// the oldest notes waiting to be sent.
	Road, Waiting []Consignment
}

// Stock alert kinds.
const (
	AlertBatchExpiring = "batch_expiring"
	AlertBatchExpired  = "batch_expired"
	AlertLowStock      = "low_stock"
	AlertBatchHeld     = "batch_held"
)

// StockAlert is one batch (or, for low stock, one product) that needs attention.
type StockAlert struct {
	Kind         string
	ProductID    string
	ProductName  string
	BatchID      string
	BatchNumber  string
	Expiry       time.Time // the printed expiry (a date), zero for low stock
	Quantity     int64     // units in the batch that are expiring / held, or on hand for low stock
	ReorderLevel int64     // low stock only
}

// StockAlerts are the stock alerts: how many of each kind there are in all, and the first
// few of each kind (soonest expiry first; the lowest stock first).
type StockAlerts struct {
	Totals map[string]int64
	Items  []StockAlert
}

// Reminder is one of the caller's reminders, with the lead it is about (CRM owns both, so
// the lead's name, place, stage and temperature come with it).
type Reminder struct {
	ID          string
	LeadID      string
	LeadName    string
	Area        string
	City        string
	Stage       string
	Temperature string
	Note        string
	DueAt       time.Time
}

// Agenda is the caller's reminders still to do.
type Agenda struct {
	// DueToday is how many pending reminders are due before the end of today (the overdue
	// ones included); OverdueOver24h how many of those were due more than a day ago.
	DueToday, OverdueOver24h int64
	// Rows are the first few of them, the earliest due first.
	Rows []Reminder
	// Next is the earliest reminder due from now to the end of today; nil when none is left.
	Next *Reminder
}

// The kinds of request the Home's approvals widget lists besides permission requests ("" is a
// permission request): a discount above the requester's limit, and a write-off of an unpaid
// balance (Orders' approval requests); a member's sign-in email change (Identity, ADR 0078).
const (
	ApprovalKindDiscountOverride = "discount_override"
	ApprovalKindWriteOff         = "write_off"
	ApprovalKindEmailChange      = "email_change"
)

// PendingRequest is a request waiting for a decision: a permission request (Kind ""), or one of
// Orders' discount and write-off requests, which carry their document number (Ref) and value.
type PendingRequest struct {
	ID            string
	Kind          string
	RequesterName string
	CreatedAt     time.Time
	Ref           string
	// DetailBps and LimitBps are a discount override's discount and the requester's own limit.
	DetailBps int64
	LimitBps  int64
	// AmountPaise is a write-off's amount.
	AmountPaise int64
}

// Approvals are the requests waiting for a decision.
type Approvals struct {
	// Count is how many requests the caller may decide (the queue's own rule, review FA-I4),
	// counted up to the queue's window: exact up to it, a floor when CountCapped.
	Count       int64
	CountCapped bool
	// Oldest are the longest-waiting few of the counted requests, oldest first.
	Oldest []PendingRequest
	// ByKind splits the count per kind of request ("" permission, ApprovalKindDiscountOverride,
	// ApprovalKindWriteOff), each with its own longest-waiting request: the Home's "today" lists one
	// row per kind. A kind with nothing to decide is absent. The counts sum to Count.
	ByKind map[string]KindApprovals
}

// KindApprovals is one kind's share of the requests waiting for a decision.
type KindApprovals struct {
	Count  int64
	Capped bool
	// Oldest is the kind's longest-waiting request.
	Oldest PendingRequest
}

// MemberName is how a member of the company is named.
type MemberName struct {
	PersonID string
	Name     string
}

// Workday is the caller's attendance and daily report on the current business day.
type Workday struct {
	State              string // not_started, working or ended
	StartedAt, EndedAt time.Time
	WorkedMinutes      int
	Late               bool
	ReportState        string // "" while there is no report
	ReportMode         string // off, optional or required
}

// PeopleDecisions is how much of People's work waits for the caller's decision.
type PeopleDecisions struct{ Leave, Corrections, Reports int64 }

// OwnerScope is the caller's lead scope as the CRM lists read it: everything, or the leads of
// Members, plus the unassigned pool when Pool is set.
type OwnerScope struct {
	Restricted bool
	Members    []string
	Pool       bool
}

// AssigneeCount is one member's count.
type AssigneeCount struct {
	MembershipID string
	Count        int64
}

// AssigneeCounts are the members with the most of something: Total over all of them, Rows the first few.
type AssigneeCounts struct {
	Total int64
	Rows  []AssigneeCount
}

// LeadPool is the unassigned open leads.
type LeadPool struct {
	Count, NewToday int64
	Oldest          *time.Time
}

// HotLead is one hot open lead nobody has called.
type HotLead struct {
	ID, Name, City, Stage string
	LastContacted         *time.Time
}

// HotLeads are the hot open leads nobody has called: all of them counted, the first few listed.
type HotLeads struct {
	Count int64
	Rows  []HotLead
}

// Pipeline is the leads by open stage, and those converted and lost in a window.
type Pipeline struct {
	Open            []StateCount
	Converted, Lost int64
}

// Ranking is one place on the leaderboard.
type Ranking struct {
	Rank         int
	MembershipID string
	Name         string
	Value        int64
}

// Leaderboard is the top of the ranking and the caller's own place, Me nil when they are not in it.
type Leaderboard struct {
	Entries []Ranking
	Me      *Ranking
	Of      int
}

// MemberCalls is one member's calls of a day.
type MemberCalls struct {
	MembershipID     string
	Name             string
	Calls, Connected int64
}
