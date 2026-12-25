package query

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// OrderListFilter narrows the order list. Every field is off at its zero value.
type OrderListFilter struct {
	// Statuses are the order states asked for (none = every state). The port validates them.
	Statuses []string
	// Sort is the list's order (the zero value = newest placed first).
	Sort listquery.Sort
	// AmountMin / AmountMax bound the order total in paise, both inclusive; nil = unbounded.
	AmountMin *int64
	AmountMax *int64
	// Invoiced / Dispatched limit the list to orders that have an invoice, or have been dispatched.
	Invoiced   bool
	Dispatched bool
	// NumberSeq is the order number asked for (SO-0042 is 42); nil = every number.
	NumberSeq *int64
	// StockShort limits the list to orders whose stock Inventory could not hold.
	StockShort bool
	// CustomerLeadID is the canonical id of the customer lead ("" = every customer).
	CustomerLeadID string
	// Customer is a starts-with, case-insensitive match on the customer's contact name ("" = every
	// customer, LB-10). The handler resolves it to lead ids through the lead directory.
	Customer string
	// PlacedFrom / PlacedTo bound created_at (the order's placed instant):
	// created_at >= PlacedFrom and created_at < PlacedTo. Nil = unbounded.
	PlacedFrom *time.Time
	PlacedTo   *time.Time
	// RestrictToLeads limits the list to orders whose customer lead is in LeadIDs
	// (possibly none). The handler sets it from the caller's lead scope (ADR 0075);
	// the port never does.
	RestrictToLeads bool
	LeadIDs         []string
}

// QuotationListFilter narrows the quotation list; same semantics as [OrderListFilter].
type QuotationListFilter struct {
	// Statuses are the states asked for (none = every state).
	Statuses []string
	// Sort is the list's order (the zero value = newest placed first).
	Sort listquery.Sort
	// AmountMin / AmountMax bound the current total in paise, both inclusive; nil = unbounded.
	AmountMin *int64
	AmountMax *int64
	// NeedsApproval limits the list to quotations with an open approval request.
	NeedsApproval bool
	// NumberSeq is the document number asked for (QT-0042 is 42); nil = every number.
	NumberSeq       *int64
	CustomerLeadID  string
	Customer        string
	PlacedFrom      *time.Time
	PlacedTo        *time.Time
	RestrictToLeads bool
	LeadIDs         []string
}

// OrderReader is the read side of the order list, declared with its consumer;
// the implementation lives in orders/adapters. Rows come ordered
// (created_at DESC, id DESC) per ADR 0038, after cursor, at most limit.
type OrderReader interface {
	// CountOrders counts the rows ListOrders' filter holds, no further than limit.
	CountOrders(ctx context.Context, tenantID tenancy.ID, filter OrderListFilter, limit int) (int, error)
	ListOrders(ctx context.Context, tenantID tenancy.ID, filter OrderListFilter, cursor pagination.Cursor, limit int) ([]OrderView, error)
}

// QuotationReader is the read side of the quotation list.
type QuotationReader interface {
	CountQuotations(ctx context.Context, tenantID tenancy.ID, filter QuotationListFilter, limit int) (int, error)
	ListQuotations(ctx context.Context, tenantID tenancy.ID, filter QuotationListFilter, cursor pagination.Cursor, limit int) ([]QuotationView, error)
}

// PlacedDays is a placed-date filter in calendar days of the company's business day (RW2-3): From and
// To are date-only values, both inclusive; nil = unbounded. The handler turns them into the
// Filter's PlacedFrom / PlacedTo instants with the company's UTC offset; the port never sets those.
type PlacedDays struct {
	From *time.Time
	To   *time.Time
}

// placedRange resolves days into [from, to) instants of the company's business day.
func placedRange(ctx context.Context, policy PolicyReader, tid tenancy.ID, days PlacedDays) (from, to *time.Time, err error) {
	if days.From == nil && days.To == nil {
		return nil, nil, nil
	}
	if policy == nil {
		return nil, nil, errors.New("placed-date filter needs the commerce policy wired")
	}
	p, err := policy.ReadPolicy(ctx, tid)
	if err != nil {
		return nil, nil, fmt.Errorf("read the business day: %w", err)
	}
	off := p.Policy.Expiry.BusinessDayUTCOffsetMinutes
	if days.From != nil {
		v := expiry.DayStart(*days.From, off)
		from = &v
	}
	if days.To != nil {
		v := expiry.DayStart(days.To.AddDate(0, 0, 1), off) // the whole of that day
		to = &v
	}
	return from, to, nil
}

// CompanyOffsetMinutes is the company's business-day offset, which an export's dates and file name use.
func (h ListOrdersPageHandler) CompanyOffsetMinutes(ctx context.Context, tid tenancy.ID) (int, error) {
	if h.policy == nil {
		return 0, errors.New("an export needs the commerce policy wired")
	}
	p, err := h.policy.ReadPolicy(ctx, tid)
	if err != nil {
		return 0, fmt.Errorf("read the business day: %w", err)
	}
	return p.Policy.Expiry.BusinessDayUTCOffsetMinutes, nil
}

// ListOrdersPageQuery is the cursor-paginated order list under tenant scope.
type ListOrdersPageQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
	Filter   OrderListFilter
	// Owners is the owner and team filter, narrowed by Scope.
	Owners listquery.OwnerQuery
	// Placed is the placed-date filter in business days; it sets Filter.PlacedFrom / PlacedTo.
	Placed PlacedDays
	// Scope is the caller's lead scope (ADR 0075); the zero Scope sees nothing.
	Scope leadscope.Scope
}

// WithClock replaces the wall clock the receivables handlers read "today" from (tests only).
// arch-test:exported-for-wiring
func WithClock(now func() time.Time) Option {
	return func(s *settings) { s.now = now }
}

// WithListMeasure wires the scoped-list measurement (ADR 0076 F3): two histograms on meter and a
// Debug line on log. Either may be nil; the default records nothing.
func WithListMeasure(meter metric.Meter, log *slog.Logger) Option {
	return func(s *settings) {
		l := &s.scopedListLog
		if log != nil {
			l.log = log
		}
		if meter == nil {
			return
		}
		var err error
		if l.leadIDsBound, err = meter.Int64Histogram("leadkart.orders.scoped_list.lead_ids_bound",
			metric.WithDescription("Lead ids a scoped orders or quotations list was bound to (ADR 0076 F3: build the owner column past 50,000)."),
			metric.WithUnit("{lead}")); err != nil {
			l.log.Error("orders: cannot create the lead_ids_bound histogram", "err", err)
		}
		if l.duration, err = meter.Float64Histogram("leadkart.orders.scoped_list.duration",
			metric.WithDescription("Duration of a scoped orders or quotations list (ADR 0076 F3: build the owner column past a p95 of 150 ms)."),
			metric.WithUnit("ms")); err != nil {
			l.log.Error("orders: cannot create the scoped list duration histogram", "err", err)
		}
	}
}

// scopedListLog is the measurement ADR 0076 F3 waits on: for every list restricted to a caller's
// scope, how many lead ids the list was bound to and how long it took, as two histograms (a log line
// per page of every rep would be the cost of measuring, review G4 final M-8). When a scoped list binds
// more than 50,000 lead ids or its 95th percentile passes 150 ms, the owner column on orders and
// quotations is built; until then these are the only evidence.
type scopedListLog struct {
	log          *slog.Logger
	leadIDsBound metric.Int64Histogram
	duration     metric.Float64Histogram
	now          func() time.Time
}

func newSettings(opts []Option) settings {
	s := settings{scopedListLog: scopedListLog{log: slog.New(slog.DiscardHandler), now: time.Now}}
	for _, o := range opts {
		o(&s)
	}
	return s
}

// start is the instant a scoped list began, for [scopedListLog.record].
func (l scopedListLog) start() time.Time { return l.now() }

// record measures one scoped list; a whole-company list (restricted false) binds no ids and is not
// measured.
func (l scopedListLog) record(ctx context.Context, list string, tenantID tenancy.ID, scope leadscope.Scope, restricted bool, leadIDsBound int, started time.Time) {
	if !restricted {
		return
	}
	elapsed := l.now().Sub(started)
	attrs := metric.WithAttributes(attribute.String("list", list))
	if l.leadIDsBound != nil {
		l.leadIDsBound.Record(ctx, int64(leadIDsBound), attrs)
	}
	if l.duration != nil {
		l.duration.Record(ctx, float64(elapsed.Microseconds())/1000, attrs)
	}
	if l.log.Enabled(ctx, slog.LevelDebug) {
		l.log.DebugContext(ctx, "scoped list",
			"list", list, "tenant_id", tenantID.String(),
			"members_in_scope", scope.MemberCount(), "lead_ids_bound", leadIDsBound,
			"duration_ms", elapsed.Milliseconds())
	}
}

// ListOrdersPageHandler returns a keyset-paginated page of orders.
type ListOrdersPageHandler struct {
	orders    OrderReader
	leads     LeadSource
	measure   scopedListLog
	customers customerNames
	policy    PolicyReader
	members   MemberNameReader
	team      TeamReader
}

// NewListOrdersPageHandler wires the handler. leads answers which leads belong to a scope.
func NewListOrdersPageHandler(orders OrderReader, leads LeadSource, opts ...Option) ListOrdersPageHandler {
	if orders == nil {
		panic("query: NewListOrdersPageHandler orders required")
	}
	if leads == nil {
		panic("query: NewListOrdersPageHandler leads required")
	}
	st := newSettings(opts)
	return ListOrdersPageHandler{orders: orders, leads: leads, measure: st.scopedListLog, customers: customerNames{st.customers}, policy: st.policy, members: st.members, team: st.team}
}

// Handle asks the reader for one row more than the page holds;
// pagination.BuildPage turns the extra row into HasMore + next_cursor. A scope
// that sees no lead at all answers an empty page without reading.
func (h ListOrdersPageHandler) Handle(ctx context.Context, q ListOrdersPageQuery) (pagination.Page[OrderView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[OrderView]{}, errors.New("orders list_orders: tenant id required")
	}
	started := h.measure.start()
	filter, err := h.filterOf(ctx, q)
	if err != nil {
		return pagination.Page[OrderView]{}, fmt.Errorf("orders list_orders: %w", err)
	}
	if filter.seesNobody() {
		h.measure.record(ctx, "orders", q.TenantID, q.Scope, true, 0, started)
		return pagination.Page[OrderView]{Items: []OrderView{}}, nil
	}
	q.Filter = filter
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.orders.ListOrders(ctx, q.TenantID, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[OrderView]{}, fmt.Errorf("orders list_orders: %w", err)
	}
	h.measure.record(ctx, "orders", q.TenantID, q.Scope, q.Filter.RestrictToLeads, len(q.Filter.LeadIDs), started)
	markStalledReleases(rows, h.measure.now())
	if err := h.customers.nameOrders(ctx, q.TenantID, rows); err != nil {
		return pagination.Page[OrderView]{}, fmt.Errorf("orders list_orders: %w", err)
	}
	if err := nameOverriders(ctx, h.members, q.TenantID, rows); err != nil {
		return pagination.Page[OrderView]{}, fmt.Errorf("orders list_orders: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersOrders, q.TenantID), func(v OrderView) pagination.Cursor {
		return salesCursor(q.Filter.Sort, v.ID, v.CreatedAt, v.GrandTotalPaise)
	})
	if err != nil {
		return pagination.Page[OrderView]{}, err
	}
	if page.Items == nil {
		page.Items = []OrderView{}
	}
	return page, nil
}

// filterOf is the filter the list reads under: the placed days as instants and the lead scope.
func (h ListOrdersPageHandler) filterOf(ctx context.Context, q ListOrdersPageQuery) (OrderListFilter, error) {
	f := q.Filter
	var err error
	if f.PlacedFrom, f.PlacedTo, err = placedRange(ctx, h.policy, q.TenantID, q.Placed); err != nil {
		return OrderListFilter{}, err
	}
	f.LeadIDs, f.RestrictToLeads, err = h.customers.ownedLeads(ctx, q.TenantID, f.Customer, q.Owners, q.Scope, h.team, h.leads)
	if err != nil {
		return OrderListFilter{}, err
	}
	return f, nil
}

func (f OrderListFilter) seesNobody() bool { return f.RestrictToLeads && len(f.LeadIDs) == 0 }

// Count is how many orders q's list holds, counting no further than limit (the export's size check).
func (h ListOrdersPageHandler) Count(ctx context.Context, q ListOrdersPageQuery, limit int) (int, error) {
	f, err := h.filterOf(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("orders count_orders: %w", err)
	}
	if f.seesNobody() {
		return 0, nil
	}
	n, err := h.orders.CountOrders(ctx, q.TenantID, f, limit)
	if err != nil {
		return 0, fmt.Errorf("orders count_orders: %w", err)
	}
	return n, nil
}

// ListQuotationsPageQuery is the cursor-paginated quotation list under tenant scope.
type ListQuotationsPageQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
	Filter   QuotationListFilter
	// Owners is the owner and team filter, narrowed by Scope.
	Owners listquery.OwnerQuery
	Placed PlacedDays // as [ListOrdersPageQuery.Placed]
	Scope  leadscope.Scope
}

// ListQuotationsPageHandler returns a keyset-paginated page of quotations.
type ListQuotationsPageHandler struct {
	quotations QuotationReader
	leads      LeadSource
	measure    scopedListLog
	customers  customerNames
	policy     PolicyReader
	team       TeamReader
}

// NewListQuotationsPageHandler wires the handler.
func NewListQuotationsPageHandler(quotations QuotationReader, leads LeadSource, opts ...Option) ListQuotationsPageHandler {
	if quotations == nil {
		panic("query: NewListQuotationsPageHandler quotations required")
	}
	if leads == nil {
		panic("query: NewListQuotationsPageHandler leads required")
	}
	st := newSettings(opts)
	return ListQuotationsPageHandler{quotations: quotations, leads: leads, measure: st.scopedListLog, customers: customerNames{st.customers}, policy: st.policy, team: st.team}
}

// filterOf is the list's filter with the placed days and the caller's lead scope applied.
func (h ListQuotationsPageHandler) filterOf(ctx context.Context, q ListQuotationsPageQuery) (QuotationListFilter, error) {
	f := q.Filter
	var err error
	if f.PlacedFrom, f.PlacedTo, err = placedRange(ctx, h.policy, q.TenantID, q.Placed); err != nil {
		return f, err
	}
	f.LeadIDs, f.RestrictToLeads, err = h.customers.ownedLeads(ctx, q.TenantID, f.Customer, q.Owners, q.Scope, h.team, h.leads)
	return f, err
}

// Count counts the rows the list would show for q, at most limit (the export accept's cap).
func (h ListQuotationsPageHandler) Count(ctx context.Context, q ListQuotationsPageQuery, limit int) (int, error) {
	f, err := h.filterOf(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("orders count_quotations: %w", err)
	}
	if f.RestrictToLeads && len(f.LeadIDs) == 0 {
		return 0, nil
	}
	return h.quotations.CountQuotations(ctx, q.TenantID, f, limit)
}

// Handle mirrors [ListOrdersPageHandler.Handle].
func (h ListQuotationsPageHandler) Handle(ctx context.Context, q ListQuotationsPageQuery) (pagination.Page[QuotationView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[QuotationView]{}, errors.New("orders list_quotations: tenant id required")
	}
	started := h.measure.start()
	f, err := h.filterOf(ctx, q)
	if err != nil {
		return pagination.Page[QuotationView]{}, fmt.Errorf("orders list_quotations: %w", err)
	}
	restricted, leadIDs := f.RestrictToLeads, f.LeadIDs
	if restricted && len(leadIDs) == 0 {
		h.measure.record(ctx, "quotations", q.TenantID, q.Scope, restricted, 0, started)
		return pagination.Page[QuotationView]{Items: []QuotationView{}}, nil
	}
	q.Filter = f
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.quotations.ListQuotations(ctx, q.TenantID, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[QuotationView]{}, fmt.Errorf("orders list_quotations: %w", err)
	}
	h.measure.record(ctx, "quotations", q.TenantID, q.Scope, restricted, len(leadIDs), started)
	if err := h.customers.nameQuotations(ctx, q.TenantID, rows); err != nil {
		return pagination.Page[QuotationView]{}, fmt.Errorf("orders list_quotations: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersQuotations, q.TenantID), func(v QuotationView) pagination.Cursor {
		return salesCursor(q.Filter.Sort, v.ID, v.CreatedAt, v.GrandTotalPaise)
	})
	if err != nil {
		return pagination.Page[QuotationView]{}, err
	}
	if page.Items == nil {
		page.Items = []QuotationView{}
	}
	return page, nil
}
