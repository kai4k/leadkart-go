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
// order knows its customer lead, CRM knows the name ([LeadNamer]).
type OrderRow struct {
	ID             string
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
// business-day offset from UTC (the clock "today" and "this month" run on) and the
// default credit terms (the only due date Go knows: per-customer terms do not exist).
type BusinessPolicy struct {
	OffsetMinutes   int
	CreditTermsDays int
}

// ReceivableBuckets is how many paise are owed, by the age of the invoice in whole days
// since it was issued: 0-15, 16-30, 31-60 and over 60.
type ReceivableBuckets struct{ D0to15, D16to30, D31to60, Over60 int64 }

// ReceivableRow is one invoice that is overdue by the default credit terms.
type ReceivableRow struct {
	InvoiceID      string
	InvoiceNumber  string
	CustomerLeadID string
	IssuedAt       time.Time
	// OutstandingPaise is what is still owed on the invoice.
	OutstandingPaise int64
}

// Receivables is what customers owe, read from the denormalised outstanding projection
// (never a scan of every invoice): the total, what is past the default terms, the
// ageing, and the oldest overdue invoices.
type Receivables struct {
	ToCollectPaise   int64
	OverduePaise     int64
	Buckets          ReceivableBuckets
	OverdueInvoices  int64
	OverdueCustomers int64
	CustomersOver30  int64
	Oldest           []ReceivableRow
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
	// Receivables reads what is owed as of the instant, ageing it by the invoice's
	// age and calling an invoice overdue once termsDays have passed since it was issued.
	Receivables(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, asOf time.Time, termsDays, rows int) (Receivables, error)
	// CollectedByDay is what came in per business day over [from, to), days with
	// nothing left out; refunds are not collections.
	CollectedByDay(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, from, to time.Time, offsetMinutes int) ([]DayAmount, error)
	// RecentPayments returns the newest payments received, at most limit.
	RecentPayments(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, limit int) ([]PaymentRow, error)
	// TopProducts is the best-selling products of the orders placed in [from, to).
	TopProducts(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, from, to time.Time, limit int) ([]ProductSale, error)
	// SalesBySeller is what each team member's orders placed in [from, to) sold for.
	SalesBySeller(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, from, to time.Time, limit int) ([]SellerSale, error)
}

// LeadName is how a lead is named on a Home row.
type LeadName struct {
	Name string
	City string
}

// LeadNamer is what CRM states about its own leads for the Home: their names.
type LeadNamer interface {
	// Names answers the name and city of each lead id that exists in the tenant. One
	// call per Home, with every id its rows need: never one per row.
	Names(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]LeadName, error)
}

// CompanyNamer is what Identity states about the company for the Home: its name.
type CompanyNamer interface {
	// Name is the company's display name.
	Name(ctx context.Context, tenantID tenancy.ID) (string, error)
}
