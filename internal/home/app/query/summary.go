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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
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
	permCatalogRead   = "inventory.catalog.read"
	permDispatchRead  = "dispatch.consignment_notes.read"
	permLeadsRead     = "crm.leads.read"
	permTargetsManage = "orders.targets.manage"

	permAttendanceManage    = "people.attendance.manage"
	permAttendanceManageAll = "people.attendance.manage_all"
	permLeaveApprove        = "people.leave.approve"
	permLeaveApproveAll     = "people.leave.approve_all"
	permReportsReview       = "people.reports.review"
	permReportsReadAll      = "people.reports.read_all"
	permTasksRead           = "tasks.work_items.read"

	fanOut = 4
)

// Query is one request: who asks, in which company, for which Home. Scope is the caller's
// lead scope over orders, already resolved by the port from their permissions; Tier names
// it for the answer ("own", "team" or "all").
type Query struct {
	TenantID tenancy.ID
	// MembershipID is the caller's own membership (their reminders, their approvals).
	MembershipID string
	Kind         Kind
	// Has reports whether the caller holds a permission (the effective set, implications
	// and the see-everything tier included).
	Has   func(permission string) bool
	Scope leadscope.Scope
	Tier  string
	// Approvals is the caller's own approver queue, bound by the port; nil decides nothing.
	// The approvals widget and the permission-requests row of "today" follow it exactly
	// (review RG1-I2), never a permission alone.
	Approvals ApprovalQueue
	// TargetReach resolves whom the caller sets sales targets for (authn.ResolveReach over
	// orders.targets.manage), bound by the port and read only when the "targets to set" row is
	// asked (from day 25); nil reaches nobody.
	TargetReach func(ctx context.Context) (leadscope.Reach, error)
	// Period is the date range of the period-shaped widgets; empty is this month.
	Period PeriodKey
	// LeadScope is the caller's CRM lead scope, TeamScope their team-performance scope; both are
	// asked only by the opt-in widgets.
	LeadScope, TeamScope ScopeFor
	// NoLayout is a session that reads no member layout (impersonation).
	NoLayout bool
}

// decides reports whether the caller may decide any permission request.
func (q Query) decides() bool { return q.Approvals != nil && q.Approvals.Decides() }

// Summary is the answer.
type Summary struct {
	Kind        Kind
	AsOf        time.Time
	CompanyName string
	Scope       string
	Period      PeriodRange
	Widgets     Widgets
	// Addable is the opt-in widgets the caller may place; Layout is their arrangement of this Home.
	Addable []string
	Layout  *LayoutView
}

// Deps are the facts the Home composes: each module states its own, nobody imports anyone.
type Deps struct {
	Orders OrdersFacts
	// Leads names the customer leads of the rows: CRM's one batched contact read (RG2-M8).
	Leads     ContactReader
	Companies CompanyNamer
	// Assigned answers which leads the scope's members hold (the source the module lists use).
	Assigned  LeadSource
	Dispatch  DispatchReader
	Inventory InventoryFacts
	Reminders ReminderReader
	Identity  IdentityReader
	// Targets counts the members still without next month's target (the "targets to set" row).
	Targets TargetCounter
	People  PeopleFacts
	Tasks   TaskReviewCounter
	Now     func() time.Time
	Layouts LayoutReader
	Board   CRMBoard
	// Performance answers the leaderboard and the team's calls.
	Performance Performance
}

// SummaryHandler composes the Home.
type SummaryHandler struct {
	targets   TargetCounter
	orders    OrdersFacts
	leads     ContactReader
	companies CompanyNamer
	assigned  LeadSource
	dispatch  DispatchReader
	inventory InventoryFacts
	reminders ReminderReader
	identity  IdentityReader
	people    PeopleFacts
	tasks     TaskReviewCounter
	now       func() time.Time

	layouts     LayoutReader
	board       CRMBoard
	performance Performance
}

// NewSummaryHandler wires the handler.
func NewSummaryHandler(d Deps) SummaryHandler {
	if d.Orders == nil || d.Leads == nil || d.Companies == nil || d.Assigned == nil || d.Dispatch == nil || d.Inventory == nil || d.Reminders == nil || d.Identity == nil || d.Targets == nil ||
		d.People == nil || d.Tasks == nil ||
		d.Layouts == nil || d.Board == nil || d.Performance == nil {
		panic("query: NewSummaryHandler needs its facts and the lead source")
	}
	if d.Now == nil {
		panic("query: NewSummaryHandler now required")
	}
	return SummaryHandler{
		targets: d.Targets, orders: d.Orders, leads: d.Leads, companies: d.Companies, assigned: d.Assigned,
		dispatch: d.Dispatch, inventory: d.Inventory, reminders: d.Reminders, identity: d.Identity, people: d.People, tasks: d.Tasks, now: d.Now,
		layouts: d.Layouts, board: d.Board, performance: d.Performance,
	}
}

// clock is the company's business day laid over the instant the request began.
type clock struct {
	started  time.Time
	loc      *time.Location
	monthEnd time.Time // end of this month, business time
	dayStart time.Time // start of today, business time
	dayEnd   time.Time
	// cutoff is a day before the request began: what "waited over 24 h" means.
	cutoff time.Time
	// today is the business date as a UTC midnight (stock expiry is a printed date).
	today  time.Time
	policy homefacts.BusinessPolicy
	// period is the asked date range; collFrom and collTo are the days of the collections
	// card (the last seven days unless another period was asked).
	period           window
	collFrom, collTo time.Time
}

// newClock lays the business day over started through the one conversion the orders lists'
// placed days use too (expiry.BusinessDay / expiry.DayStart at the commerce policy's offset):
// the Home's "today" and a list's "placed today" are the same instants.
func newClock(started time.Time, p homefacts.BusinessPolicy) clock {
	off := p.OffsetMinutes
	loc := time.FixedZone("business", off*60)
	today := expiry.BusinessDay(started, off)
	at := func(day time.Time) time.Time { return expiry.DayStart(day, off).In(loc) }
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	return clock{
		started: started, loc: loc, policy: p,
		monthEnd: at(month.AddDate(0, 1, 0)), dayStart: at(today), dayEnd: at(today.AddDate(0, 0, 1)),
		cutoff: started.AddDate(0, 0, -1), today: today,
	}
}

// setPeriod lays the asked range over the clock. The collections card keeps its seven days
// for this month; the campus reads the same days and is never on a Home with that card.
func (c *clock) setPeriod(key PeriodKey, collections bool) {
	c.period = newWindow(key, c.today, c.policy)
	c.collFrom, c.collTo = c.today.AddDate(0, 0, -6), c.today
	if !collections || key == PeriodThisMonth {
		return
	}
	c.collFrom, c.collTo = c.period.fromDay, c.period.toDay
	if c.collTo.After(c.today) {
		c.collTo = c.today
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
	want := h.widgetsFor(q)
	key := cmp.Or(q.Period, PeriodThisMonth)
	clk.setPeriod(key, want.collections)
	n := want.needs()

	// The caller's scope, turned into lead ids ONCE, and only when a wanted fact reads
	// inside it (review RG1-M4: a stock-only Home pays no scope query). Unresolved, the
	// restriction reaches nothing (fail closed), never the whole company.
	r := homefacts.LeadRestriction{Restricted: true}
	if n.leadScoped() {
		members, restricted := q.Scope.LeadFilter()
		r = homefacts.LeadRestriction{Restricted: restricted}
		if restricted && len(members) > 0 {
			leadIDs, err := h.assigned.LeadIDsAssignedTo(ctx, q.TenantID, members)
			if err != nil {
				return Summary{}, fmt.Errorf("home summary: scope: %w", err)
			}
			r.LeadIDs = leadIDs
		}
	}

	g, name, err := h.gather(ctx, q, r, clk, n)
	if err != nil {
		return Summary{}, err
	}
	names, err := h.resolve(ctx, q.TenantID, r, g)
	if err != nil {
		return Summary{}, err
	}
	s := Summary{Kind: q.Kind, AsOf: started.In(clk.loc), CompanyName: name, Scope: q.Tier, Period: PeriodRange{
		Key: key, From: clk.period.fromDay.Format(time.DateOnly), To: clk.period.toDay.Format(time.DateOnly),
	}}
	h.compose(&s.Widgets, want, clk, g, names)
	if err := h.extras(ctx, q, clk, &s); err != nil {
		return Summary{}, fmt.Errorf("home summary: %w", err)
	}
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
	topSales    []homefacts.ProductSale
	dispatch    homefacts.DispatchState
	stock       homefacts.StockAlerts
	agenda      homefacts.Agenda
	approvals   homefacts.Approvals
	sellers     []homefacts.SellerSale
	todayCounts []homefacts.StateCount
	members     int64
	cheques     homefacts.Cheques
	workday     homefacts.Workday
	decisions   homefacts.PeopleDecisions
	toReview    int64
	targetFacts
}

// targetFacts are the sales-target facts of an answer.
type targetFacts struct {
	// goals are the targets of the members in scope for this month (a member with none is absent).
	goals map[string]int64
	// teamSales is what each member in scope sold this month (the team card measured against
	// the targets); a member with no sale is absent.
	teamSales map[string]int64
	// byDay is what was sold per business day from the start of last month to now.
	byDay []homefacts.DayIndexAmount
	// ownGoal and ownSold are the caller's own target and sales this month.
	ownGoal *int64
	ownSold int64
	// toSet is how many members the caller sets targets for still have none for next month
	// (asked from day 25).
	toSet int64
}

// memberScope is the caller's orders scope as a restriction on members (whose targets and
// sales count): the whole company, or the members the scope holds.
func (q Query) memberScope() homefacts.MemberRestriction {
	return homefacts.MemberRestriction{All: q.Scope.Unrestricted(), Members: q.Scope.Members()}
}

// gatherTargets starts the target facts the wanted widgets need, each goroutine writing its own
// variable; the returned function composes them and is called after the group has waited. The
// caller's own target and sales come out of the scope's reads when those run (every scope holds
// the caller), so the Home reads each fact once.
func (h SummaryHandler) gatherTargets(ctx context.Context, group *errgroup.Group, q Query, r homefacts.LeadRestriction, clk clock, n needs) func() targetFacts {
	var (
		goals, teamSales   map[string]int64
		ownGoals, ownSales map[string]int64
		byDay              []homefacts.DayIndexAmount
		toSet              int64
	)
	win := clk.period
	basis := clk.policy.Basis
	if n.goals {
		group.Go(func() error {
			v, err := h.goals(ctx, q.TenantID, win.months, q.memberScope())
			goals = v
			return wrap("targets", err)
		})
	}
	if n.teamSales {
		group.Go(func() error {
			v, err := h.orders.MemberSales(ctx, q.TenantID, q.memberScope(), basis, win.targetFrom, win.until)
			teamSales = v
			return wrap("team sales", err)
		})
	}
	if n.salesByDay {
		group.Go(func() error {
			v, err := h.orders.SalesByDay(ctx, q.TenantID, r, basis, win.prevFrom, win.until)
			byDay = v
			return wrap("sales by day", err)
		})
	}
	own := homefacts.MemberRestriction{Members: []string{q.MembershipID}}
	if n.ownTarget && !n.goals {
		group.Go(func() error {
			v, err := h.goals(ctx, q.TenantID, win.months, own)
			ownGoals = v
			return wrap("own target", err)
		})
	}
	if n.ownTarget && !n.teamSales {
		group.Go(func() error {
			v, err := h.orders.MemberSales(ctx, q.TenantID, own, basis, win.targetFrom, win.until)
			ownSales = v
			return wrap("own sales", err)
		})
	}
	if n.nextTargets && clk.today.Day() >= targetsToSetFromDay && q.TargetReach != nil {
		group.Go(func() error {
			reach, err := q.TargetReach(ctx)
			if err != nil {
				return wrap("targets reach", err)
			}
			v, err := h.targets.ToSet(ctx, q.TenantID, reach, clk.monthEnd.Format(periodLayout))
			toSet = v
			return wrap("targets to set", err)
		})
	}
	return func() targetFacts {
		f := targetFacts{goals: goals, teamSales: teamSales, byDay: byDay, toSet: toSet}
		if n.goals {
			ownGoals = goals
		}
		if n.teamSales {
			ownSales = teamSales
		}
		if g, ok := ownGoals[q.MembershipID]; ok && n.ownTarget {
			f.ownGoal = &g
		}
		f.ownSold = ownSales[q.MembershipID]
		return f
	}
}

// goals sums the members' monthly targets over the period.
// shortcut: one read per month (at most 12); a ranged statement if the year view is slow.
func (h SummaryHandler) goals(ctx context.Context, tenant tenancy.ID, months []string, scope homefacts.MemberRestriction) (map[string]int64, error) {
	sum := map[string]int64{}
	for _, month := range months {
		got, err := h.orders.Goals(ctx, tenant, month, scope)
		if err != nil {
			return nil, err
		}
		for member, paise := range got {
			sum[member] += paise
		}
	}
	return sum, nil
}

// gatherPeople adds the People and Tasks facts to the fan-out.
func (h SummaryHandler) gatherPeople(gctx context.Context, group *errgroup.Group, q Query, n needs, workday *homefacts.Workday, decisions *homefacts.PeopleDecisions, toReview *int64) {
	if n.workday {
		group.Go(func() error {
			v, err := h.people.Workday(gctx, q.TenantID, q.MembershipID)
			*workday = v
			return wrap("workday", err)
		})
	}
	if n.decisions {
		group.Go(func() error {
			v, err := h.people.PendingDecisions(gctx, q.TenantID)
			*decisions = v
			return wrap("people decisions", err)
		})
	}
	if n.tasksToReview {
		group.Go(func() error {
			v, err := h.tasks.ToReview(gctx, q.TenantID, q.MembershipID)
			*toReview = v
			return wrap("tasks to review", err)
		})
	}
}

// gather runs every fact the wanted widgets need, concurrently and bounded. One goroutine
// per fact, each writing its own variable; the answer is composed after Wait.
func (h SummaryHandler) gather(ctx context.Context, q Query, r homefacts.LeadRestriction, clk clock, n needs) (gathered, string, error) {
	var (
		name        string
		stateCounts []homefacts.StateCount
		queues      map[string]homefacts.WaitingOrders
		recent      []homefacts.OrderRow
		recv        homefacts.Receivables
		collected   []homefacts.DayAmount
		payments    []homefacts.PaymentRow
		topSales    []homefacts.ProductSale
		dispatch    homefacts.DispatchState
		stock       homefacts.StockAlerts
		agenda      homefacts.Agenda
		approvals   homefacts.Approvals
		sellers     []homefacts.SellerSale
		todayCounts []homefacts.StateCount
		members     int64
		cheques     homefacts.Cheques
		workday     homefacts.Workday
		decisions   homefacts.PeopleDecisions
		toReview    int64
	)
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(fanOut)
	group.Go(func() error {
		v, err := h.companies.Name(gctx, q.TenantID)
		name = v
		return wrap("company name", err)
	})
	if n.stateCounts {
		group.Go(func() error {
			v, err := h.orders.StateCounts(gctx, q.TenantID, r, clk.period.from, clk.period.until)
			stateCounts = v
			return wrap("orders by state", err)
		})
	}
	if len(n.queueStates) > 0 {
		group.Go(func() error {
			v, err := h.orders.Queues(gctx, q.TenantID, r, clk.cutoff, n.queueStates, n.queueRows)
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
			v, err := h.orders.Receivables(gctx, q.TenantID, r, clk.today, n.receivableRows)
			recv = v
			return wrap("receivables", err)
		})
	}
	if n.cheques {
		group.Go(func() error {
			v, err := h.orders.Cheques(gctx, q.TenantID, r, clk.today)
			cheques = v
			return wrap("cheques", err)
		})
	}
	if n.collected {
		group.Go(func() error {
			v, err := h.orders.CollectedByDay(gctx, q.TenantID, r,
				expiry.DayStart(clk.collFrom, clk.policy.OffsetMinutes).UTC(),
				expiry.DayStart(clk.collTo.AddDate(0, 0, 1), clk.policy.OffsetMinutes).UTC(), clk.policy.OffsetMinutes)
			collected = v
			return wrap("collections", err)
		})
	}
	if n.payments > 0 {
		group.Go(func() error {
			v, err := h.orders.RecentPayments(gctx, q.TenantID, r, n.payments, clk.policy.OffsetMinutes)
			payments = v
			return wrap("recent payments", err)
		})
	}
	if n.topProducts > 0 {
		group.Go(func() error {
			v, err := h.orders.TopProducts(gctx, q.TenantID, r, clk.policy.Basis, clk.period.from, clk.period.until, n.topProducts)
			topSales = v
			return wrap("top products", err)
		})
	}
	if n.dispatchRoad > 0 || n.dispatchWaiting > 0 {
		group.Go(func() error {
			v, err := h.dispatch.State(gctx, q.TenantID, r, clk.started, clk.cutoff, n.dispatchRoad, n.dispatchWaiting)
			dispatch = v
			return wrap("dispatch", err)
		})
	}
	if n.stockPerKind > 0 {
		group.Go(func() error {
			v, err := h.inventory.StockAlerts(gctx, q.TenantID, clk.today, n.stockPerKind)
			stock = v
			return wrap("stock alerts", err)
		})
	}
	if n.stateCountsToday {
		group.Go(func() error {
			v, err := h.orders.StateCounts(gctx, q.TenantID, r, clk.dayStart.UTC(), clk.dayEnd.UTC())
			todayCounts = v
			return wrap("orders today", err)
		})
	}
	if n.members {
		group.Go(func() error {
			v, err := h.identity.ActiveMembers(gctx, q.TenantID)
			members = v
			return wrap("active members", err)
		})
	}
	if n.agenda {
		group.Go(func() error {
			v, err := h.reminders.Agenda(gctx, q.TenantID, q.MembershipID, clk.started, clk.dayEnd.UTC(), clk.cutoff, n.agendaRows)
			agenda = v
			return wrap("reminders", err)
		})
	}
	if n.approvalRows > 0 && q.decides() {
		group.Go(func() error {
			v, err := q.Approvals.Decidable(gctx, q.TenantID, n.approvalRows)
			approvals = v
			return wrap("approvals", err)
		})
	}
	if n.sellerRows > 0 {
		group.Go(func() error {
			v, err := h.orders.SalesBySeller(gctx, q.TenantID, r, clk.policy.Basis, clk.period.from, clk.period.until, n.sellerRows)
			sellers = v
			return wrap("sales by seller", err)
		})
	}
	h.gatherPeople(gctx, group, q, n, &workday, &decisions, &toReview)
	targets := h.gatherTargets(gctx, group, q, r, clk, n)
	if err := group.Wait(); err != nil {
		return gathered{}, "", err
	}
	t := targets()
	return gathered{
		targetFacts: t,
		stateCounts: stateCounts, queues: queues, recent: recent, recv: recv, collected: collected, payments: payments,
		topSales: topSales, dispatch: dispatch, stock: stock, agenda: agenda, approvals: approvals, sellers: teamRowsOf(sellers, t),
		todayCounts: todayCounts, members: members, cheques: cheques,
		workday: workday, decisions: decisions, toReview: toReview,
	}, name, nil
}

// resolved are the display names the rows need, resolved in as few calls as the data allows:
// every customer lead in ONE call (a dispatch note names its own lead), every product in one.
type resolved struct {
	leads    map[string]leadcontact.Contact
	products map[string]string
	members  map[string]homefacts.MemberName
	// orders are the orders the waiting notes are about, read for their size.
	orders map[string]homefacts.OrderRow
}

func (n resolved) lead(id string) leadcontact.Contact { return n.leads[id] }

// resolve names every customer lead and product the rows need, and reads the size of the orders
// the waiting notes are about (inside the same lead restriction).
func (h SummaryHandler) resolve(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, g gathered) (resolved, error) {
	var products map[string]string
	var members map[string]homefacts.MemberName
	var leads map[string]leadcontact.Contact
	var orders map[string]homefacts.OrderRow
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(fanOut)
	if len(g.sellers) > 0 {
		group.Go(func() error {
			ids := make([]string, 0, len(g.sellers))
			for _, s := range g.sellers {
				ids = append(ids, s.MembershipID)
			}
			v, err := h.identity.MemberNames(gctx, tenantID, ids)
			members = v
			return wrap("member names", err)
		})
	}
	if ids := g.productIDs(); len(ids) > 0 {
		group.Go(func() error {
			v, err := h.inventory.ProductNames(gctx, tenantID, ids)
			products = v
			return wrap("product names", err)
		})
	}
	// Every row names its customer lead itself (a note carries the order's), so ONE call names them
	// all; the orders are read beside it, only for the size the dispatch peek shows.
	if leadIDs := g.leadIDs(); len(leadIDs) > 0 {
		group.Go(func() error {
			v, err := h.leads.Contacts(gctx, tenantID, leadIDs)
			leads = v
			return wrap("lead names", err)
		})
	}
	if orderIDs := g.dispatchOrderIDs(); len(orderIDs) > 0 {
		group.Go(func() error {
			v, err := h.orders.Customers(gctx, tenantID, r, orderIDs)
			orders = v
			return wrap("order sizes", err)
		})
	}
	if err := group.Wait(); err != nil {
		return resolved{}, err
	}
	return resolved{leads: leads, products: products, members: members, orders: orders}, nil
}

func appendUnique(ids []string, id string) []string {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	return append(ids, id)
}

// leadIDs are the customer leads the order, invoice, payment and consignment rows name.
func (g gathered) leadIDs() []string {
	var ids []string
	for _, c := range slices.Concat(g.dispatch.Road, g.dispatch.Waiting) {
		ids = appendUnique(ids, c.CustomerLeadID)
	}
	for _, o := range g.recent {
		ids = appendUnique(ids, o.CustomerLeadID)
	}
	for _, w := range g.queues {
		for _, o := range w.Oldest {
			ids = appendUnique(ids, o.CustomerLeadID)
		}
	}
	for _, o := range g.recv.Oldest {
		ids = appendUnique(ids, o.CustomerLeadID)
	}
	for _, p := range g.payments {
		ids = appendUnique(ids, p.CustomerLeadID)
	}
	if f := g.cheques.FirstToDeposit; f != nil {
		ids = appendUnique(ids, f.CustomerLeadID)
	}
	if f := g.cheques.FirstNoticeDue; f != nil {
		ids = appendUnique(ids, f.CustomerLeadID)
	}
	if f := g.cheques.LatestBounced; f != nil {
		ids = appendUnique(ids, f.CustomerLeadID)
	}
	return ids
}

// dispatchOrderIDs are the orders the waiting notes are about (the dispatch peek shows their size).
func (g gathered) dispatchOrderIDs() []string {
	var ids []string
	for _, c := range g.dispatch.Waiting {
		ids = appendUnique(ids, c.OrderID)
	}
	return ids
}

// productIDs are the products the top-products bars name.
func (g gathered) productIDs() []string {
	ids := make([]string, 0, len(g.topSales))
	for _, s := range g.topSales {
		ids = append(ids, s.ProductID)
	}
	return ids
}
