// Package query holds the Home summary read (web contract A-1): one call per Home that
// composes, for the caller, the widgets of that Home from the facts each module states
// about its own data ([homefacts]).
//
// The Home owns no table. It owns three decisions: which widgets a Home kind shows,
// which of them the caller may see (a widget the caller may not see is ABSENT, never
// null and never a locked placeholder), and which slice of the records each is
// computed over (the caller's lead scope, resolved ONCE per request, ADR 0075/0076).
//
// Cost: every fact is one bounded, indexed read (receivables come from a projection, not a
// scan of invoices); the facts of one answer run concurrently, a bounded fan-out, each in
// its own short tenant transaction; every customer name the rows need is fetched in ONE
// call. Consistency: there is no single snapshot across the facts, so the widgets of one
// answer can differ by the milliseconds the request took; none is needed for a glance
// screen. as_of is the instant the request began.
package query

import (
	"context"
	"errors"
	"fmt"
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

// The permissions that gate the widgets (internal/identity/domain/permission).
const (
	permOrdersReadAll = "orders.orders.read_all"
	permOrdersRead    = "orders.orders.read"
	permInvoicesRead  = "orders.invoices.read"
	permPaymentsRead  = "orders.payments.read"
	permUsersView     = "identity.users.view"
	permStockRead     = "inventory.stock.read"

	fanOut = 4
)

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

// Deps are the facts the Home composes: each module states its own, nobody imports anyone.
type Deps struct {
	Orders    homefacts.OrdersFacts
	Leads     homefacts.LeadNamer
	Companies homefacts.CompanyNamer
	// Assigned answers which leads the scope's members hold (the source the module lists use).
	Assigned leadscope.LeadSource
	Now      func() time.Time
}

// SummaryHandler composes the Home.
type SummaryHandler struct {
	orders    homefacts.OrdersFacts
	leads     homefacts.LeadNamer
	companies homefacts.CompanyNamer
	assigned  leadscope.LeadSource
	now       func() time.Time
}

// NewSummaryHandler wires the handler.
func NewSummaryHandler(d Deps) SummaryHandler {
	if d.Orders == nil || d.Leads == nil || d.Companies == nil || d.Assigned == nil {
		panic("query: NewSummaryHandler needs its facts and the lead source")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return SummaryHandler{orders: d.Orders, leads: d.Leads, companies: d.Companies, assigned: d.Assigned, now: d.Now}
}

// clock is the company's business day laid over the instant the request began.
type clock struct {
	started    time.Time
	loc        *time.Location
	monthStart time.Time // start of this month, business time
	monthEnd   time.Time
	dayStart   time.Time // start of today, business time
	weekStart  time.Time // start of the day six days ago: the collections week
	dayEnd     time.Time
	policy     homefacts.BusinessPolicy
}

func newClock(started time.Time, p homefacts.BusinessPolicy) clock {
	loc := time.FixedZone("business", p.OffsetMinutes*60)
	local := started.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
	return clock{
		started: started, loc: loc, policy: p,
		monthStart: month, monthEnd: month.AddDate(0, 1, 0),
		dayStart: day, dayEnd: day.AddDate(0, 0, 1), weekStart: day.AddDate(0, 0, -6),
	}
}

// Handle answers the Home for the caller.
func (h SummaryHandler) Handle(ctx context.Context, q Query) (Summary, error) {
	started := h.now()
	policy, err := h.orders.Policy(ctx, q.TenantID)
	if err != nil {
		return Summary{}, fmt.Errorf("home summary: policy: %w", err)
	}
	clk := newClock(started, policy)

	// The caller's scope, turned into lead ids ONCE; every widget reads inside it.
	leadIDs, restricted, err := q.Scope.LeadFilter(ctx, h.assigned, q.TenantID)
	if err != nil {
		return Summary{}, fmt.Errorf("home summary: scope: %w", err)
	}
	r := homefacts.LeadRestriction{Restricted: restricted, LeadIDs: leadIDs}

	want := h.widgetsFor(q)
	g, name, err := h.gather(ctx, q, r, clk, want)
	if err != nil {
		return Summary{}, err
	}
	names, err := h.namesFor(ctx, q.TenantID, g)
	if err != nil {
		return Summary{}, err
	}
	s := Summary{Kind: q.Kind, AsOf: started.In(clk.loc), CompanyName: name, Scope: q.Tier}
	h.compose(&s.Widgets, want, clk, g, names)
	return s, nil
}

func wrap(what string, err error) error {
	if err != nil {
		return fmt.Errorf("home summary: %s: %w", what, err)
	}
	return nil
}

// gathered is what the fan-out collected, before names are put on the rows.
type gathered struct {
	stateCounts []homefacts.StateCount
	queues      map[string]homefacts.WaitingOrders
	recent      []homefacts.OrderRow
	recv        homefacts.Receivables
	collected   []homefacts.DayAmount
	payments    []homefacts.PaymentRow
}

// gather runs every fact the wanted widgets need, concurrently and bounded. One goroutine
// per fact, each writing its own variable; the answer is composed after Wait.
func (h SummaryHandler) gather(ctx context.Context, q Query, r homefacts.LeadRestriction, clk clock, want wanted) (gathered, string, error) {
	n := want.needs()
	var (
		name        string
		stateCounts []homefacts.StateCount
		queues      map[string]homefacts.WaitingOrders
		recent      []homefacts.OrderRow
		recv        homefacts.Receivables
		collected   []homefacts.DayAmount
		payments    []homefacts.PaymentRow
	)
	cutoff := clk.started.AddDate(0, 0, -1) // a day ago: what "waited over 24 h" means
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(fanOut)
	group.Go(func() error {
		v, err := h.companies.Name(gctx, q.TenantID)
		name = v
		return wrap("company name", err)
	})
	if n.stateCounts {
		group.Go(func() error {
			v, err := h.orders.StateCounts(gctx, q.TenantID, r, clk.monthStart.UTC(), clk.monthEnd.UTC())
			stateCounts = v
			return wrap("orders by state", err)
		})
	}
	if len(n.queueStates) > 0 {
		group.Go(func() error {
			v, err := h.orders.Queues(gctx, q.TenantID, r, cutoff, n.queueStates, n.queueRows)
			queues = v
			return wrap("order queues", err)
		})
	}
	if n.recent > 0 {
		group.Go(func() error {
			v, err := h.orders.Recent(gctx, q.TenantID, r, n.recent)
			recent = v
			return wrap("recent orders", err)
		})
	}
	if n.receivables {
		group.Go(func() error {
			v, err := h.orders.Receivables(gctx, q.TenantID, r, clk.started, clk.policy.CreditTermsDays, n.receivableRows)
			recv = v
			return wrap("receivables", err)
		})
	}
	if n.collected {
		group.Go(func() error {
			v, err := h.orders.CollectedByDay(gctx, q.TenantID, r, clk.weekStart.UTC(), clk.dayEnd.UTC(), clk.policy.OffsetMinutes)
			collected = v
			return wrap("collections", err)
		})
	}
	if n.payments > 0 {
		group.Go(func() error {
			v, err := h.orders.RecentPayments(gctx, q.TenantID, r, n.payments)
			payments = v
			return wrap("recent payments", err)
		})
	}
	if err := group.Wait(); err != nil {
		return gathered{}, "", err
	}
	return gathered{stateCounts: stateCounts, queues: queues, recent: recent, recv: recv, collected: collected, payments: payments}, name, nil
}

// namesFor names every customer lead the rows need, in ONE call.
func (h SummaryHandler) namesFor(ctx context.Context, tenantID tenancy.ID, g gathered) (map[string]homefacts.LeadName, error) {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, o := range g.recent {
		add(o.CustomerLeadID)
	}
	for _, w := range g.queues {
		for _, o := range w.Oldest {
			add(o.CustomerLeadID)
		}
	}
	for _, o := range g.recv.Oldest {
		add(o.CustomerLeadID)
	}
	for _, p := range g.payments {
		add(p.CustomerLeadID)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	names, err := h.leads.Names(ctx, tenantID, ids)
	return names, wrap("lead names", err)
}
