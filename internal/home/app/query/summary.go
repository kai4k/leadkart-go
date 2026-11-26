// Package query holds the Home summary read (web contract A-1): one call per Home that
// composes, for the caller, the widgets of that Home from the facts each module states
// about its own data ([homefacts]).
//
// The Home owns no table. It owns three decisions: which widgets a Home kind shows,
// which of them the caller may see (a widget the caller may not see is ABSENT, never
// null and never a locked placeholder), and which slice of the records each is
// computed over (the caller's lead scope, resolved ONCE per request, ADR 0075/0076).
//
// Consistency: each widget is read in its own short tenant transaction, concurrently
// (a bounded fan-out), so the widgets of one answer can differ by the milliseconds the
// request took; there is no single snapshot across modules and none is needed for a
// glance screen. as_of is the instant the request began.
package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Kind is the Home the web renders. The web picks it from the caller's permissions; Go
// only answers that kind's widgets.
type Kind string

// The four Homes.
const (
	KindOwner    Kind = "owner"
	KindOffice   Kind = "office"
	KindRep      Kind = "rep"
	KindAccounts Kind = "accounts"
)

// ErrInvalidKind is a kind that is not one of the four Homes.
var ErrInvalidKind = errors.New("home summary: invalid kind")

// ParseKind validates a kind.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case KindOwner, KindOffice, KindRep, KindAccounts:
		return k, nil
	}
	return "", ErrInvalidKind
}

// The permissions that gate the widgets implemented here (internal/identity/domain/permission).
const (
	permOrdersReadAll   = "orders.orders.read_all"
	permOrdersRead      = "orders.orders.read"
	permInvoicesRead    = "orders.invoices.read"
	invoiceQueueRows    = 4
	myOrdersRows        = 4
	fanOut              = 4
	periodLayout        = "2006-01"
	flagOver24h         = "over_24h"
	orderStateCancelled = "cancelled"
	orderStateComplete  = "complete"
)

// orderStateRank is the order's lifecycle, the order its states are listed in.
var orderStateRank = map[string]int{
	"quotation_draft": 0, "quotation_approved": 1, "token_paid": 2, "confirmed": 3,
	"packed": 4, "invoiced": 5, "dispatched": 6, "delivered": 7, orderStateComplete: 8,
}

// Query is one request: who asks, in which company, for which Home. Scope is the caller's
// lead scope over orders, already resolved by the port from their permissions; Tier names
// it for the answer ("own", "team" or "all").
type Query struct {
	TenantID tenancy.ID
	Kind     Kind
	// Has reports whether the caller holds a permission (the effective set, implications
	// and the see-everything tier included).
	Has   func(permission string) bool
	Scope leadscope.Scope
	Tier  string
}

// Summary is the answer.
type Summary struct {
	Kind        Kind
	AsOf        time.Time
	CompanyName string
	Scope       string
	Widgets     Widgets
}

// Widgets holds the widgets the caller may see for the kind; a nil one is absent.
type Widgets struct {
	OrdersMonth     *OrdersMonth
	MyOrders        *MyOrders
	InvoicesToRaise *InvoicesToRaise
}

// OrdersMonth is how the month's orders stand, by state.
type OrdersMonth struct {
	Period                   string
	Total                    int64
	ByState                  []StateCount
	Open                     int64
	WaitingOver24hForInvoice int64
}

// StateCount is the orders of one state in the month.
type StateCount struct {
	State string
	Count int64
}

// MyOrders is the caller's newest orders.
type MyOrders struct{ Items []OrderLine }

// OrderLine is one order of MyOrders.
type OrderLine struct {
	ID         string
	Name       string
	TotalPaise int64
	State      string
}

// InvoicesToRaise is the queue of packed orders that wait for an invoice.
type InvoicesToRaise struct {
	Count int64
	Items []InvoiceToRaise
}

// InvoiceToRaise is one packed order waiting for its invoice, oldest first.
type InvoiceToRaise struct {
	ID          string
	Name        string
	Place       string
	Items       int64
	Flag        string // "over_24h" or ""
	AmountPaise int64
}

// SummaryHandler composes the Home.
type SummaryHandler struct {
	orders    homefacts.OrdersFacts
	leads     homefacts.LeadNamer
	companies homefacts.CompanyNamer
	assigned  leadscope.LeadSource
	now       func() time.Time
}

// NewSummaryHandler wires the handler. assigned answers which leads the scope's members
// hold (the same source the module lists use).
func NewSummaryHandler(orders homefacts.OrdersFacts, leads homefacts.LeadNamer, companies homefacts.CompanyNamer, assigned leadscope.LeadSource, now func() time.Time) SummaryHandler {
	if orders == nil || leads == nil || companies == nil || assigned == nil {
		panic("query: NewSummaryHandler needs its facts and the lead source")
	}
	if now == nil {
		now = time.Now
	}
	return SummaryHandler{orders: orders, leads: leads, companies: companies, assigned: assigned, now: now}
}

// gathered is what the fan-out collected, before names are put on the rows.
type gathered struct {
	stateCounts []homefacts.StateCount
	packed      homefacts.WaitingOrders
	recent      []homefacts.OrderRow
}

// Handle answers the Home for the caller.
func (h SummaryHandler) Handle(ctx context.Context, q Query) (Summary, error) {
	started := h.now()
	offsetMin, err := h.orders.BusinessOffsetMinutes(ctx, q.TenantID)
	if err != nil {
		return Summary{}, fmt.Errorf("home summary: business day: %w", err)
	}
	local := started.In(time.FixedZone("business", offsetMin*60))
	monthStart := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, local.Location())

	// The caller's scope, turned into lead ids ONCE; every widget reads inside it.
	leadIDs, restricted, err := q.Scope.LeadFilter(ctx, h.assigned, q.TenantID)
	if err != nil {
		return Summary{}, fmt.Errorf("home summary: scope: %w", err)
	}
	r := homefacts.LeadRestriction{Restricted: restricted, LeadIDs: leadIDs}

	want := h.widgetsFor(q)
	// One goroutine per fact, each writing its own variable; the answer is composed after Wait.
	var (
		name        string
		stateCounts []homefacts.StateCount
		packed      homefacts.WaitingOrders
		recent      []homefacts.OrderRow
	)
	cutoff := started.AddDate(0, 0, -1) // a day ago: what "waited over 24 h" means
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(fanOut)
	group.Go(func() error {
		n, nerr := h.companies.Name(gctx, q.TenantID)
		name = n
		return wrap("company name", nerr)
	})
	if want.ordersMonth {
		group.Go(func() error {
			c, cerr := h.orders.StateCounts(gctx, q.TenantID, r, monthStart.UTC(), monthStart.AddDate(0, 1, 0).UTC())
			stateCounts = c
			return wrap("orders by state", cerr)
		})
	}
	if want.ordersMonth || want.invoices {
		group.Go(func() error {
			limit := invoiceQueueRows
			if !want.invoices {
				limit = 1 // only the counts are wanted
			}
			p, perr := h.orders.PackedWaitingForInvoice(gctx, q.TenantID, r, cutoff, limit)
			packed = p
			return wrap("invoice queue", perr)
		})
	}
	if want.myOrders {
		group.Go(func() error {
			rows, rerr := h.orders.Recent(gctx, q.TenantID, r, myOrdersRows)
			recent = rows
			return wrap("recent orders", rerr)
		})
	}
	if err := group.Wait(); err != nil {
		return Summary{}, err
	}
	g := gathered{stateCounts: stateCounts, packed: packed, recent: recent}

	names, err := h.namesFor(ctx, q.TenantID, want, g)
	if err != nil {
		return Summary{}, err
	}
	s := Summary{Kind: q.Kind, AsOf: started.In(local.Location()), CompanyName: name, Scope: q.Tier}
	if want.ordersMonth {
		s.Widgets.OrdersMonth = ordersMonth(monthStart, g)
	}
	if want.myOrders {
		s.Widgets.MyOrders = myOrders(g.recent, names)
	}
	if want.invoices {
		s.Widgets.InvoicesToRaise = invoicesToRaise(cutoff, g.packed, names)
	}
	return s, nil
}

func wrap(what string, err error) error {
	if err != nil {
		return fmt.Errorf("home summary: %s: %w", what, err)
	}
	return nil
}

// wanted is which widgets the kind shows AND the caller may see.
type wanted struct{ ordersMonth, myOrders, invoices bool }

func (h SummaryHandler) widgetsFor(q Query) wanted {
	return wanted{
		ordersMonth: q.Kind == KindOwner && q.Has(permOrdersReadAll),
		myOrders:    q.Kind == KindRep && q.Has(permOrdersRead),
		invoices:    q.Kind == KindAccounts && q.Has(permInvoicesRead),
	}
}

// namesFor names every customer lead the rows need, in ONE call.
func (h SummaryHandler) namesFor(ctx context.Context, tenantID tenancy.ID, want wanted, g gathered) (map[string]homefacts.LeadName, error) {
	var ids []string
	seen := map[string]bool{}
	add := func(rows []homefacts.OrderRow) {
		for _, r := range rows {
			if !seen[r.CustomerLeadID] {
				seen[r.CustomerLeadID] = true
				ids = append(ids, r.CustomerLeadID)
			}
		}
	}
	if want.myOrders {
		add(g.recent)
	}
	if want.invoices {
		add(g.packed.Oldest)
	}
	names, err := h.leads.Names(ctx, tenantID, ids)
	return names, wrap("lead names", err)
}

func ordersMonth(monthStart time.Time, g gathered) *OrdersMonth {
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
		Period: monthStart.Format(periodLayout), Total: total, ByState: byState,
		Open: total - complete, WaitingOver24hForInvoice: g.packed.OverCutoff,
	}
}

func myOrders(rows []homefacts.OrderRow, names map[string]homefacts.LeadName) *MyOrders {
	out := &MyOrders{Items: make([]OrderLine, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, OrderLine{ID: r.ID, Name: names[r.CustomerLeadID].Name, TotalPaise: r.TotalPaise, State: r.State})
	}
	return out
}

func invoicesToRaise(cutoff time.Time, w homefacts.WaitingOrders, names map[string]homefacts.LeadName) *InvoicesToRaise {
	out := &InvoicesToRaise{Count: w.Total, Items: make([]InvoiceToRaise, 0, len(w.Oldest))}
	for _, r := range w.Oldest {
		n := names[r.CustomerLeadID]
		it := InvoiceToRaise{ID: r.ID, Name: n.Name, Place: n.City, Items: r.Items, AmountPaise: r.TotalPaise}
		if r.At.Before(cutoff) {
			it.Flag = flagOver24h
		}
		out.Items = append(out.Items, it)
	}
	return out
}
