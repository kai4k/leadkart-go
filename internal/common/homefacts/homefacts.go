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

// OrdersFacts is what Orders states about its own orders for the Home.
type OrdersFacts interface {
	// BusinessOffsetMinutes is the company's business-day offset from UTC (its
	// commerce policy), the clock the Home's "today" and "this month" are read on.
	BusinessOffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error)
	// StateCounts counts the orders placed in [from, to) by state.
	StateCounts(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, from, to time.Time) ([]StateCount, error)
	// PackedWaitingForInvoice is the queue of packed orders with no invoice yet; the
	// cut-off is the instant before which an order has waited too long.
	PackedWaitingForInvoice(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, cutoff time.Time, limit int) (WaitingOrders, error)
	// Recent returns the newest orders placed, at most limit.
	Recent(ctx context.Context, tenantID tenancy.ID, r LeadRestriction, limit int) ([]OrderRow, error)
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
