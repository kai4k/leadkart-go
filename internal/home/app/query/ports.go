package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader answers who is under a member in the reporting tree: the one read of
// Identity's reporting tree a lead scope needs (common/leadscope, ADR 0075). The composition
// root binds it to identity/adapters ReportingTreePG.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// LeadSource answers which leads are assigned to whom. It is read-only and tenant-scoped;
// the implementation lives in the composition root, because the assignment is owned by CRM
// and another module may not read its schema.
type LeadSource interface {
	// LeadIDsAssignedTo returns the ids of the tenant's leads whose current
	// assignee is one of members.
	LeadIDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error)
	// AssigneeOf returns a lead's current assignee ("" when it is unassigned) and whether the
	// lead exists in the tenant at all: an unknown lead is not an unassigned one.
	AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (assignee string, found bool, err error)
}

// ContactReader is the batched lead-contact read (CRM's LeadDirectory answers it): the module holds
// only lead ids and learns who each lead is without reading CRM's schema.
type ContactReader interface {
	// Contacts returns the contact of each lead id that exists in the tenant, keyed by the id. Ids that
	// are unknown are absent from the map. One round trip whatever the number of ids.
	Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error)
}

// OrdersFacts is what Orders states about its own orders for the Home.
type OrdersFacts interface {
	// Policy is the company's commerce policy as the Home reads it.
	Policy(ctx context.Context, tenantID tenancy.ID) (homefacts.BusinessPolicy, error)
	// StateCounts counts the orders placed in [from, to) by state.
	StateCounts(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time) ([]homefacts.StateCount, error)
	// Queues is, per asked state, the orders standing in it: how many in all, how many
	// have waited longer than the cut-off, and the oldest perState of them. A state with
	// no orders is absent from the answer. One statement for every state.
	Queues(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, cutoff time.Time, states []string, perState int) (map[string]homefacts.WaitingOrders, error)
	// Recent returns the newest orders placed, at most limit.
	Recent(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, limit int) ([]homefacts.OrderRow, error)
	// Receivables reads what is owed as of the business day today (a UTC-midnight date), ageing it by
	// days past each invoice's stored due date; an invoice is overdue once its due date has passed.
	Receivables(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, today time.Time, rows int) (homefacts.Receivables, error)
	// Cheques reads the cheque register's counters and first rows as of the business day today.
	Cheques(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, today time.Time) (homefacts.Cheques, error)
	// CollectedByDay is what came in per business day over [from, to), days with
	// nothing left out; refunds are not collections.
	CollectedByDay(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time, offsetMinutes int) ([]homefacts.DayAmount, error)
	// RecentPayments returns the newest money received (receipts and cleared cheques), at most limit, newest business
	// day first; offsetMinutes is the company's business-day offset, which dates a cheque's money on the receipts' day grid.
	RecentPayments(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, limit, offsetMinutes int) ([]homefacts.PaymentRow, error)
	// TopProducts is the best-selling products of [from, to) on the sales basis
	// ([homefacts.BusinessPolicy.Basis]: billed, or orders placed).
	TopProducts(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, basis string, from, to time.Time, limit int) ([]homefacts.ProductSale, error)
	// SalesBySeller is what each team member sold in [from, to) on the sales basis,
	// credited to the order's seller.
	SalesBySeller(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, basis string, from, to time.Time, limit int) ([]homefacts.SellerSale, error)
	// Customers answers, for each order id, the order's customer lead and size (the
	// company's own orders, for the Dispatch rows): a primary-key lookup per id, one call.
	// An order outside the lead restriction is left out (defence in depth: the Dispatch
	// rows are already read inside it).
	Customers(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, orderIDs []string) (map[string]homefacts.OrderRow, error)
	// Goals is the money target of each member in scope for one month (YYYY-MM); a member
	// with none is absent. With nothing set the map is empty.
	Goals(ctx context.Context, tenantID tenancy.ID, period string, m homefacts.MemberRestriction) (map[string]int64, error)
	// MemberSales is what each member in scope sold in [from, to), credited to the order's
	// seller, on the sales basis; a member with no sale is absent.
	MemberSales(ctx context.Context, tenantID tenancy.ID, m homefacts.MemberRestriction, basis string, from, to time.Time) (map[string]int64, error)
	// SalesByDay is what was sold per business day in [from, to) inside the lead restriction,
	// on the sales basis; Day counts whole days since from. Days with nothing are left out.
	SalesByDay(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, basis string, from, to time.Time) ([]homefacts.DayIndexAmount, error)
}

// TargetCounter is what Orders states about the sales targets a caller sets, for the Home. It
// is bound at the composition root (the people are Identity's and CRM's data).
type TargetCounter interface {
	// ToSet counts the members reach covers who sell, are active and have no target for the
	// month (YYYY-MM): exact, in a fixed number of reads. A reach that covers nobody is 0.
	ToSet(ctx context.Context, tenantID tenancy.ID, reach leadscope.Reach, period string) (int64, error)
}

// DispatchReader is what Dispatch states about its own consignment notes for the Home.
type DispatchReader interface {
	// State reads the open consignment notes as of now, inside the lead restriction (the
	// notes of the orders of those leads, the scope of the dispatch list, ADR 0076 N-9);
	// sendCutoff is the instant before which a waiting note has waited too long. At most
	// roadRows and waitingRows rows.
	State(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, now, sendCutoff time.Time, roadRows, waitingRows int) (homefacts.DispatchState, error)
}

// InventoryFacts is what Inventory states about its own stock for the Home.
type InventoryFacts interface {
	// StockAlerts reads the alerts as of the business day today, at most perKind items of
	// each kind. A batch is expired once its printed expiry is before today, and expiring
	// within its product's alert threshold; low stock is a product under its reorder level.
	StockAlerts(ctx context.Context, tenantID tenancy.ID, today time.Time, perKind int) (homefacts.StockAlerts, error)
	// ProductNames answers the name of each product id that exists in the tenant. One call
	// per Home, with every id its rows need.
	ProductNames(ctx context.Context, tenantID tenancy.ID, productIDs []string) (map[string]string, error)
}

// ReminderReader is what CRM states about the caller's own reminders for the Home.
type ReminderReader interface {
	// Agenda reads the reminders assigned to the membership, as of now; dayEnd is the end of
	// the business day; cutoff the instant before which a reminder is over a day late.
	Agenda(ctx context.Context, tenantID tenancy.ID, membershipID string, now, dayEnd, cutoff time.Time, rows int) (homefacts.Agenda, error)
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
	Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (homefacts.Approvals, error)
}

// IdentityReader is what Identity states about the company's people for the Home.
type IdentityReader interface {
	// MemberNames answers the name and person of each membership id of the company, any
	// status (a leaver's name still resolves). One call per Home.
	MemberNames(ctx context.Context, tenantID tenancy.ID, membershipIDs []string) (map[string]homefacts.MemberName, error)
	// ActiveMembers counts the company's active members.
	ActiveMembers(ctx context.Context, tenantID tenancy.ID) (int64, error)
}

// CompanyNamer is what Identity states about the company for the Home: its name.
type CompanyNamer interface {
	// Name is the company's display name.
	Name(ctx context.Context, tenantID tenancy.ID) (string, error)
}

// CompletenessCounter counts the gaps of the kinds a module owns: one [completeness.Total] per kind
// and one [completeness.Count] per gap field of the kind (a field no record misses may be left out).
// Its predicates mirror the domain's MissingFields rule, which the module's parity test holds equal.
type CompletenessCounter interface {
	Counts(ctx context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error)
}

// ToFixCounter counts the rows an import could not place that wait in the company's import inbox,
// open, per import kind (suppliers, products, ...); a kind with none is absent.
type ToFixCounter interface {
	ToFix(ctx context.Context, tenantID tenancy.ID) (map[string]int64, error)
}

// CompanyGapReader answers the gaps of the company's own profile (kind company), in the order its
// domain lists them.
type CompanyGapReader interface {
	CompanyGaps(ctx context.Context, tenantID tenancy.ID) ([]completeness.Gap, error)
}

// PeopleFacts answers the "Your day" widget and People's "today" rows; both follow the caller on ctx.
type PeopleFacts interface {
	Workday(ctx context.Context, tenantID tenancy.ID, membershipID string) (homefacts.Workday, error)
	PendingDecisions(ctx context.Context, tenantID tenancy.ID) (homefacts.PeopleDecisions, error)
}

// TaskReviewCounter answers how many tasks wait for a member's review.
type TaskReviewCounter interface {
	ToReview(ctx context.Context, tenantID tenancy.ID, reviewer string) (int64, error)
}
