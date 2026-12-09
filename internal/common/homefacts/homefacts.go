// Package homefacts is the read contract of the Home summary (web contract A-1): the
// small, plain facts each module can state about its own data for the Home screen.
//
// The Home composes facts from several modules, and a module may not read another's
// schema (CLAUDE.md rule 2) nor import it (rule 1). So the interfaces and the value
// types live here, in neutral ground: the Home (internal/home) consumes them, and each
// owning module implements the ones about its own tables in its own adapters, binding
// nothing but this package. The composition root hands the implementations to the Home.
//
// Every method is read-only, takes the tenant explicitly and answers inside one tenant
// transaction, so RLS binds as well as the statement's own tenant filter.
package homefacts

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
// order knows its customer lead, CRM knows the name (leadcontact.ContactReader).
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

// OrdersFacts is what Orders states about its own orders for the Home.
type OrdersFacts interface {
	// Policy is the company's commerce policy as the Home reads it.
	Policy(ctx context.Context, tenantID tenancy.ID) (BusinessPolicy, error)
	// StateCounts counts the orders placed in [from, to) by state.
	StateCounts(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, from, to time.Time) ([]StateCount, error)
	// Queues is, per asked state, the orders standing in it: how many in all, how many
	// have waited longer than the cut-off, and the oldest perState of them. A state with
	// no orders is absent from the answer. One statement for every state.
	Queues(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, cutoff time.Time, states []string, perState int) (map[string]WaitingOrders, error)
	// Recent returns the newest orders placed, at most limit.
	Recent(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, limit int) ([]OrderRow, error)
	// Receivables reads what is owed as of the business day today (a UTC-midnight date), ageing it by
	// days past each invoice's stored due date; an invoice is overdue once its due date has passed.
	Receivables(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, today time.Time, rows int) (Receivables, error)
	// Cheques reads the cheque register's counters and first rows as of the business day today.
	Cheques(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, today time.Time) (Cheques, error)
	// CollectedByDay is what came in per business day over [from, to), days with
	// nothing left out; refunds are not collections.
	CollectedByDay(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, from, to time.Time, offsetMinutes int) ([]DayAmount, error)
	// RecentPayments returns the newest payments received, at most limit.
	RecentPayments(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, limit int) ([]PaymentRow, error)
	// TopProducts is the best-selling products of [from, to) on the sales basis
	// ([BusinessPolicy.Basis]: billed, or orders placed).
	TopProducts(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, basis string, from, to time.Time, limit int) ([]ProductSale, error)
	// SalesBySeller is what each team member sold in [from, to) on the sales basis,
	// credited to the order's seller.
	SalesBySeller(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, basis string, from, to time.Time, limit int) ([]SellerSale, error)
	// Customers answers, for each order id, the order's customer lead and size (the
	// company's own orders, for the Dispatch rows): a primary-key lookup per id, one call.
	// An order outside the lead restriction is left out (defence in depth: the Dispatch
	// rows are already read inside it).
	Customers(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, orderIDs []string) (map[string]OrderRow, error)
	// Goals is the money target of each member in scope for one month (YYYY-MM); a member
	// with none is absent. With nothing set the map is empty.
	Goals(ctx context.Context, tenantID tenancy.ID, period string, m MemberRestriction) (map[string]int64, error)
	// MemberSales is what each member in scope sold in [from, to), credited to the order's
	// seller, on the sales basis; a member with no sale is absent.
	MemberSales(ctx context.Context, tenantID tenancy.ID, m MemberRestriction, basis string, from, to time.Time) (map[string]int64, error)
	// SalesByDay is what was sold per business day in [from, to) inside the lead restriction,
	// on the sales basis; Day counts whole days since from. Days with nothing are left out.
	SalesByDay(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, basis string, from, to time.Time) ([]DayIndexAmount, error)
}

// TargetCounter is what Orders states about the sales targets a caller sets, for the Home. It
// is bound at the composition root (the people are Identity's and CRM's data).
type TargetCounter interface {
	// ToSet counts the members reach covers who sell, are active and have no target for the
	// month (YYYY-MM): exact, in a fixed number of reads. A reach that covers nobody is 0.
	ToSet(ctx context.Context, tenantID tenancy.ID, reach leadscope.Reach, period string) (int64, error)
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

// DispatchReader is what Dispatch states about its own consignment notes for the Home.
type DispatchReader interface {
	// State reads the open consignment notes as of now, inside the lead restriction (the
	// notes of the orders of those leads, the scope of the dispatch list, ADR 0076 N-9);
	// sendCutoff is the instant before which a waiting note has waited too long. At most
	// roadRows and waitingRows rows.
	State(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, now, sendCutoff time.Time, roadRows, waitingRows int) (DispatchState, error)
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

// InventoryFacts is what Inventory states about its own stock for the Home.
type InventoryFacts interface {
	// StockAlerts reads the alerts as of the business day today, at most perKind items of
	// each kind. A batch is expired once its printed expiry is before today, and expiring
	// within its product's alert threshold; low stock is a product under its reorder level.
	StockAlerts(ctx context.Context, tenantID tenancy.ID, today time.Time, perKind int) (StockAlerts, error)
	// ProductNames answers the name of each product id that exists in the tenant. One call
	// per Home, with every id its rows need.
	ProductNames(ctx context.Context, tenantID tenancy.ID, productIDs []string) (map[string]string, error)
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

// ReminderReader is what CRM states about the caller's own reminders for the Home.
type ReminderReader interface {
	// Agenda reads the reminders assigned to the membership, as of now; dayEnd is the end of
	// the business day; cutoff the instant before which a reminder is over a day late.
	Agenda(ctx context.Context, tenantID tenancy.ID, membershipID string, now, dayEnd, cutoff time.Time, rows int) (Agenda, error)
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

// ApprovalQueue is the caller's own approver queue, bound to them by the port (review
// RG1-I2): the pending permission requests the caller may decide under exactly the rules of
// the queue GET /permission-requests?role=approver opens (a decider below the Admin tier
// sees only the requests of members who report to them; a request they may not deny is
// left out; never their own). The Home's count is that queue's length.
type ApprovalQueue interface {
	// Decides reports whether the caller may decide any request at all (the queue's own
	// pre-check: false for an impersonation session or a member with no deciding authority).
	Decides() bool
	// Decidable counts the requests the caller may decide and returns the longest-waiting few
	// of them, oldest first: one bounded read of one set, so the count and the rows agree
	// (review FA-I4) and its cost does not grow with the queue (review FG-I1): beyond the cap
	// the count is a floor.
	Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (Approvals, error)
}

// IdentityReader is what Identity states about the company's people for the Home.
type IdentityReader interface {
	// MemberNames answers the name and person of each membership id of the company, any
	// status (a leaver's name still resolves). One call per Home.
	MemberNames(ctx context.Context, tenantID tenancy.ID, membershipIDs []string) (map[string]MemberName, error)
	// ActiveMembers counts the company's active members.
	ActiveMembers(ctx context.Context, tenantID tenancy.ID) (int64, error)
}

// CompanyNamer is what Identity states about the company for the Home: its name.
type CompanyNamer interface {
	// Name is the company's display name.
	Name(ctx context.Context, tenantID tenancy.ID) (string, error)
}
