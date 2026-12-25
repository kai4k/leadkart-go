package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

// ChequeView is a cheque as the register shows it: the stored facts, with what depends on today
// derived on the company's business date.
type ChequeView struct {
	Cheque *cheque.Cheque
	// CustomerName is the lead's contact name, filled by the handler.
	CustomerName string
	// PostDated is chequeDate > received day. DaysToDate is days from today to the cheque date
	// (negative once the date has passed); DaysToStale is days to the last presentable day.
	PostDated   bool
	StaleOn     time.Time
	DaysToDate  int
	DaysToStale int
	// Legal is the Section 138 clock of the latest return, nil when the cheque never bounced.
	Legal *cheque.Clock
	// LegalDaysLeft is the days to Legal's running deadline (negative once past); 0 when none runs.
	LegalDaysLeft int
	// OrderRefs names the orders the allocations pay (order and invoice numbers), by order id.
	OrderRefs map[string]OrderRef
}

// ChequeView names for the register's lists (the web's section nav).
const (
	ChequeViewToDeposit  = "to_deposit"  // in hand, its date has arrived, not yet stale
	ChequeViewPostDated  = "post_dated"  // in hand, its date is ahead
	ChequeViewStale      = "stale"       // in hand, more than three months past its date: hand it back
	ChequeViewInClearing = "in_clearing" // deposited
	ChequeViewBounced    = "bounced"
	ChequeViewCleared    = "cleared"
	ChequeViewReturned   = "returned" // handed back to the drawer
	ChequeViewSettled    = "settled"  // bounced, then the drawer paid: closed
)

// IsValidChequeView reports whether v names a list.
func IsValidChequeView(v string) bool {
	switch v {
	case ChequeViewToDeposit, ChequeViewPostDated, ChequeViewStale, ChequeViewInClearing, ChequeViewBounced, ChequeViewCleared, ChequeViewReturned, ChequeViewSettled:
		return true
	}
	return false
}

// ChequeFilter narrows the register. Every field is off at its zero value.
type ChequeFilter struct {
	State          string
	CustomerLeadID string
	// DueBy keeps cheques dated on or before it; DatedAfter keeps cheques dated after it.
	DueBy, DatedAfter *time.Time
	// RestrictToLeads limits the list to the customers in LeadIDs (possibly none).
	RestrictToLeads bool
	LeadIDs         []string
	// AmountMin and AmountMax are inclusive paise bounds; nil is off.
	AmountMin, AmountMax *int64
	// BankPrefix is a prefix of the drawee key (the lower-cased bank name), NumberPrefix of the cheque number.
	BankPrefix, NumberPrefix string
	// Sort orders the page; the zero value is cheque date ascending.
	Sort listquery.Sort
}

// OrderRef is what an allocation's order is called: the order number and its invoice's printed number
// ("" before it is invoiced).
type OrderRef struct {
	OrderNumber   string
	InvoiceNumber string
}

// ChequeReader is the read side of the register, declared with its consumer.
type ChequeReader interface {
	// ListCheques returns cheques in filter.Sort order after cursor, at most limit.
	ListCheques(ctx context.Context, tenantID tenancy.ID, filter ChequeFilter, cursor pagination.Cursor, limit int) ([]*cheque.Cheque, error)
	// CountCheques counts the cheques the filter keeps, at most limit.
	CountCheques(ctx context.Context, tenantID tenancy.ID, filter ChequeFilter, limit int) (int, error)
	// OrderRefs names the given orders in one read (an unknown id is absent).
	OrderRefs(ctx context.Context, tenantID tenancy.ID, orderIDs []string) (map[string]OrderRef, error)
}

// fillOrderRefs names the orders every view's allocations pay, in one read for the whole page.
func fillOrderRefs(ctx context.Context, refs ChequeReader, tid tenancy.ID, views []ChequeView) error {
	var ids []string
	for _, v := range views {
		for _, a := range v.Cheque.Allocations() {
			ids = append(ids, a.OrderID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	named, err := refs.OrderRefs(ctx, tid, ids)
	if err != nil {
		return fmt.Errorf("name the allocated orders: %w", err)
	}
	for i := range views {
		views[i].OrderRefs = named
	}
	return nil
}

func viewOfCheque(c *cheque.Cheque, today time.Time) ChequeView {
	const day = 24 * time.Hour
	v := ChequeView{
		Cheque: c, PostDated: c.IsPostDated(), StaleOn: c.StaleOn(),
		DaysToDate: int(c.ChequeDate().Sub(today) / day), DaysToStale: int(c.StaleOn().Sub(today) / day),
	}
	if rets := c.Returns(); len(rets) > 0 {
		clock := cheque.ClockOf(rets[len(rets)-1], today)
		v.Legal = &clock
		v.LegalDaysLeft, _ = clock.DaysLeft(today)
	}
	return v
}

// ListChequesPageQuery is the cursor-paginated register.
type ListChequesPageQuery struct {
	TenantID       tenancy.ID
	Cursor         pagination.Cursor
	PageSize       int
	View           string // one of the ChequeView* names, "" = every cheque
	CustomerLeadID string
	Customer       string // starts-with on the customer's contact name
	Scope          leadscope.Scope
	// Sort is zero for the view's default (history views newest first, else oldest first).
	Sort listquery.Sort
	// Dated narrows the cheque date, inclusive; it intersects with the view's own range.
	Dated        listquery.DateRange
	Amount       listquery.AmountRange
	Bank, Number string
}

// ListChequesPageHandler returns a keyset page of cheques in the asked sort.
type ListChequesPageHandler struct {
	rows      ChequeReader
	leads     LeadSource
	measure   scopedListLog
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewListChequesPageHandler wires the handler (WithPolicy required: the business date).
func NewListChequesPageHandler(rows ChequeReader, leads LeadSource, opts ...Option) ListChequesPageHandler {
	if rows == nil || leads == nil {
		panic("query: NewListChequesPageHandler reader and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewListChequesPageHandler needs WithPolicy")
	}
	return ListChequesPageHandler{rows: rows, leads: leads, measure: st.scopedListLog, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// isHistoryView reports whether a list is a history (what happened), shown newest first; the work
// lists (to deposit, post-dated, stale, in clearing) show the oldest date first, the next thing to do.
func isHistoryView(view string) bool {
	switch view {
	case ChequeViewCleared, ChequeViewBounced, ChequeViewReturned, ChequeViewSettled:
		return true
	}
	return false
}

// ChequeSortDate and ChequeSortAmount are the sort keys of the register.
const (
	ChequeSortDate   = "cheque_date"
	ChequeSortAmount = "amount"
)

// chequeSort is the sort a query reads under: the asked one, else the view's default.
func chequeSort(s listquery.Sort, view string) listquery.Sort {
	switch {
	case s != (listquery.Sort{}):
		return s
	case isHistoryView(view):
		return listquery.Sort{Key: ChequeSortDate, Dir: listquery.Desc}
	}
	return listquery.Sort{Key: ChequeSortDate, Dir: listquery.Asc}
}

// narrowDates intersects the view's (dueBy, datedAfter] range with the asked inclusive one.
func narrowDates(dueBy, datedAfter *time.Time, asked listquery.DateRange) (by, after *time.Time) {
	by, after = dueBy, datedAfter
	if asked.To != nil && (by == nil || asked.To.Before(*by)) {
		by = asked.To
	}
	if asked.From != nil {
		before := asked.From.AddDate(0, 0, -1)
		if after == nil || before.After(*after) {
			after = &before
		}
	}
	return by, after
}

// viewFilter maps a list name to its state and date range on the business day today.
func viewFilter(view string, today time.Time) (state string, dueBy, datedAfter *time.Time) {
	lastStale := cheque.FreshFrom(today).AddDate(0, 0, -1)
	switch view {
	case ChequeViewToDeposit:
		return string(cheque.StateInHand), &today, &lastStale
	case ChequeViewStale:
		return string(cheque.StateInHand), &lastStale, nil
	case ChequeViewPostDated:
		return string(cheque.StateInHand), nil, &today
	case ChequeViewInClearing:
		return string(cheque.StateDeposited), nil, nil
	case ChequeViewBounced:
		return string(cheque.StateBounced), nil, nil
	case ChequeViewCleared:
		return string(cheque.StateCleared), nil, nil
	case ChequeViewReturned:
		return string(cheque.StateReturned), nil, nil
	case ChequeViewSettled:
		return string(cheque.StateSettled), nil, nil
	}
	return "", nil, nil
}

// filterOf is the list's filter on the business day today, with the view's range and the caller's lead scope applied.
func (h ListChequesPageHandler) filterOf(ctx context.Context, q ListChequesPageQuery, today time.Time) (ChequeFilter, error) {
	leadIDs, restricted, err := h.customers.leadFilter(ctx, q.TenantID, q.Customer, q.Scope, h.leads, MaxCustomerMatches)
	if err != nil {
		return ChequeFilter{}, err
	}
	state, dueBy, datedAfter := viewFilter(q.View, today)
	dueBy, datedAfter = narrowDates(dueBy, datedAfter, q.Dated)
	return ChequeFilter{
		State: state, CustomerLeadID: q.CustomerLeadID, DueBy: dueBy, DatedAfter: datedAfter, RestrictToLeads: restricted, LeadIDs: leadIDs,
		AmountMin: q.Amount.Min, AmountMax: q.Amount.Max, BankPrefix: q.Bank, NumberPrefix: q.Number, Sort: chequeSort(q.Sort, q.View),
	}, nil
}

// Count counts the rows the list would show for q, at most limit (the export accept's cap).
func (h ListChequesPageHandler) Count(ctx context.Context, q ListChequesPageQuery, limit int) (int, error) {
	today, _, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return 0, fmt.Errorf("orders count_cheques: %w", err)
	}
	f, err := h.filterOf(ctx, q, today)
	if err != nil {
		return 0, fmt.Errorf("orders count_cheques: %w", err)
	}
	if f.RestrictToLeads && len(f.LeadIDs) == 0 {
		return 0, nil
	}
	return h.rows.CountCheques(ctx, q.TenantID, f, limit)
}

// Handle reads one page (one row more than the page holds, for HasMore).
func (h ListChequesPageHandler) Handle(ctx context.Context, q ListChequesPageQuery) (pagination.Page[ChequeView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[ChequeView]{}, errors.New("orders list_cheques: tenant id required")
	}
	today, _, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return pagination.Page[ChequeView]{}, fmt.Errorf("orders list_cheques: %w", err)
	}
	started := h.measure.start()
	f, err := h.filterOf(ctx, q, today)
	if err != nil {
		return pagination.Page[ChequeView]{}, fmt.Errorf("orders list_cheques: %w", err)
	}
	restricted, leadIDs := f.RestrictToLeads, f.LeadIDs
	if restricted && len(leadIDs) == 0 {
		h.measure.record(ctx, "cheques", q.TenantID, q.Scope, restricted, 0, started)
		return pagination.Page[ChequeView]{Items: []ChequeView{}}, nil
	}
	sort := f.Sort
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListCheques(ctx, q.TenantID, f, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ChequeView]{}, fmt.Errorf("orders list_cheques: %w", err)
	}
	h.measure.record(ctx, "cheques", q.TenantID, q.Scope, restricted, len(leadIDs), started)
	views := make([]ChequeView, len(rows))
	for i, c := range rows {
		views[i] = viewOfCheque(c, today)
	}
	if err := fillChequeCustomers(ctx, h.customers, q.TenantID, views); err != nil {
		return pagination.Page[ChequeView]{}, fmt.Errorf("orders list_cheques: %w", err)
	}
	if err := fillOrderRefs(ctx, h.rows, q.TenantID, views); err != nil {
		return pagination.Page[ChequeView]{}, fmt.Errorf("orders list_cheques: %w", err)
	}
	page, err := pagination.BuildPage(views, size, pagination.BindTenant(pagination.ListOrdersCheques, q.TenantID), func(v ChequeView) pagination.Cursor {
		c := pagination.Cursor{Key: sort.String(), ID: v.Cheque.ID().String()}
		if sort.Key == ChequeSortAmount {
			paise := v.Cheque.AmountPaise()
			c.Num = &paise
		} else {
			c.SortValue = v.Cheque.ChequeDate()
		}
		return c
	})
	if err != nil {
		return pagination.Page[ChequeView]{}, err
	}
	if page.Items == nil {
		page.Items = []ChequeView{}
	}
	return page, nil
}

func fillChequeCustomers(ctx context.Context, c customerNames, tid tenancy.ID, rows []ChequeView) error {
	return fill(ctx, c, tid, rows,
		func(v *ChequeView) string { return v.Cheque.CustomerLeadID() },
		func(v *ChequeView, k leadcontact.Contact) { v.CustomerName = k.Name })
}

// GetChequeQuery selects one cheque under the caller's lead scope.
type GetChequeQuery struct {
	TenantID tenancy.ID
	ChequeID cheque.ID
	Scope    leadscope.Scope
}

// GetChequeHandler reads one cheque.
type GetChequeHandler struct {
	cheques   ChequeLoader
	refs      ChequeReader
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetChequeHandler wires the handler (WithPolicy required). refs names the orders it pays.
func NewGetChequeHandler(cheques ChequeLoader, refs ChequeReader, leads LeadSource, opts ...Option) GetChequeHandler {
	if cheques == nil || refs == nil || leads == nil {
		panic("query: NewGetChequeHandler repository, order names and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetChequeHandler needs WithPolicy")
	}
	return GetChequeHandler{cheques: cheques, refs: refs, leads: leads, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// visible reads the cheque and checks its customer is in the caller's lead scope.
func (h GetChequeHandler) visible(ctx context.Context, q GetChequeQuery) (*cheque.Cheque, error) {
	if q.TenantID.IsZero() || q.ChequeID.IsZero() {
		return nil, errors.New("orders get_cheque: tenant and cheque id required")
	}
	c, err := h.cheques.GetByID(ctx, q.TenantID, q.ChequeID)
	if err != nil {
		return nil, err
	}
	ok, err := leadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), c.CustomerLeadID())
	if err != nil {
		return nil, fmt.Errorf("orders get_cheque: scope: %w", err)
	}
	if !ok {
		return nil, cheque.ErrNotFound
	}
	return c, nil
}

// InScope is the light scope probe a write runs first (RCV-M5): the cheque row and the lead scope only,
// no policy read or customer-name lookup. [cheque.ErrNotFound] when unknown or out of scope.
func (h GetChequeHandler) InScope(ctx context.Context, q GetChequeQuery) error {
	_, err := h.visible(ctx, q)
	return err
}

// Handle returns the cheque, or [cheque.ErrNotFound] when it is unknown or its customer is
// outside the caller's lead scope (the same answer, ADR 0075).
func (h GetChequeHandler) Handle(ctx context.Context, q GetChequeQuery) (ChequeView, error) {
	c, err := h.visible(ctx, q)
	if err != nil {
		return ChequeView{}, err
	}
	today, _, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return ChequeView{}, fmt.Errorf("orders get_cheque: %w", err)
	}
	one := []ChequeView{viewOfCheque(c, today)}
	if err := fillChequeCustomers(ctx, h.customers, q.TenantID, one); err != nil {
		return ChequeView{}, fmt.Errorf("orders get_cheque: %w", err)
	}
	if err := fillOrderRefs(ctx, h.refs, q.TenantID, one); err != nil {
		return ChequeView{}, fmt.Errorf("orders get_cheque: %w", err)
	}
	return one[0], nil
}
