package query

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// InvoiceStatus is where an invoice's money stands. The `status` filter narrows to rows of exactly
// that status, so `open` leaves out the overdue ones.
type InvoiceStatus string

// The statuses, strongest first: a cancelled invoice is never anything else, a paid one is never overdue.
const (
	InvoiceCancelled InvoiceStatus = "cancelled"
	InvoicePaid      InvoiceStatus = "paid"
	InvoiceOverdue   InvoiceStatus = "overdue"
	InvoiceOpen      InvoiceStatus = "open"
)

// IsValid reports whether s is one of the four statuses.
func (s InvoiceStatus) IsValid() bool {
	switch s {
	case InvoiceCancelled, InvoicePaid, InvoiceOverdue, InvoiceOpen:
		return true
	}
	return false
}

// InvoiceSortIssued is the invoice list's one sort key, the issue instant.
const InvoiceSortIssued = "issued_at"

var defaultInvoiceSort = listquery.Sort{Key: InvoiceSortIssued, Dir: listquery.Desc}

// InvoiceListFilter is what a caller asks of the invoices list (design 1.12), as typed: the list and,
// later, its export read the same one.
type InvoiceListFilter struct {
	// Number is one invoice number as printed, upper-cased ("" = none); NumberSeq is a bare serial (0 = none).
	// A typed number is one or the other.
	Number    string
	NumberSeq int64
	// CustomerText searches the customers' names; CustomerLeadID is one customer.
	CustomerText   string
	CustomerLeadID string
	// IssuedFrom / IssuedTo are business days, both inclusive; nil = unbounded.
	IssuedFrom, IssuedTo *time.Time
	// Status narrows to one money status ("" = all).
	Status InvoiceStatus
	// Sort orders the page; the zero Sort is newest first.
	Sort listquery.Sort
}

// InvoiceReadQuery is the filter as the reader binds it: days are instants and the customer search is
// lead ids.
type InvoiceReadQuery struct {
	Number         string
	NumberSeq      int64
	CustomerLeadID string
	// RestrictToLeads narrows to LeadIDs (the caller's lead scope and a name search); false = every lead.
	RestrictToLeads bool
	LeadIDs         []string
	// IssuedFrom / IssuedTo bound issued_at, [from, to); nil = unbounded.
	IssuedFrom, IssuedTo *time.Time
	Status               InvoiceStatus
	// Today is the company's business date: what "overdue" is judged on.
	Today time.Time
	Sort  listquery.Sort
}

// InvoiceRowView is one row of the invoices list. CustomerName and BuyerGSTIN are the invoice's own
// snapshot, never today's customer record.
type InvoiceRowView struct {
	ID             string
	Number         string
	IssuedAt       time.Time
	CustomerLeadID string
	CustomerName   string
	BuyerGSTIN     string
	PlaceOfSupply  string
	TaxablePaise   int64
	CGSTPaise      int64
	SGSTPaise      int64
	IGSTPaise      int64
	RoundOffPaise  int64
	GrandTotalPaise,
	OutstandingPaise int64
	DueOn  time.Time
	Status InvoiceStatus
	// Cancelled is the reader's fact that a cancellation note stands against the invoice.
	Cancelled bool
	OrderID   string
}

func (v *InvoiceRowView) derive(today time.Time) {
	switch {
	case v.Cancelled:
		v.Status, v.OutstandingPaise = InvoiceCancelled, 0
	case v.OutstandingPaise <= 0:
		v.Status = InvoicePaid
	case v.DueOn.Before(today):
		v.Status = InvoiceOverdue
	default:
		v.Status = InvoiceOpen
	}
}

// InvoiceReader is the read side of the invoices list, declared with its consumer.
type InvoiceReader interface {
	// ListInvoices returns the invoices matching q, in q.Sort's order (ties by id) after cursor, at most limit.
	ListInvoices(ctx context.Context, tenantID tenancy.ID, q InvoiceReadQuery, cursor pagination.Cursor, limit int) ([]InvoiceRowView, error)
	// CountInvoices counts the invoices matching q, at most limit.
	CountInvoices(ctx context.Context, tenantID tenancy.ID, q InvoiceReadQuery, limit int) (int, error)
}

// ListInvoicesPageQuery asks for one page of a company's invoices.
type ListInvoicesPageQuery struct {
	TenantID tenancy.ID
	Filter   InvoiceListFilter
	Scope    leadscope.Scope
	Cursor   pagination.Cursor
	PageSize int
}

// ListInvoicesPageHandler answers the invoices list.
type ListInvoicesPageHandler struct {
	rows      InvoiceReader
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	measure   scopedListLog
	now       func() time.Time
}

// NewListInvoicesPageHandler wires the handler. The policy option is required: the business date comes
// from it.
func NewListInvoicesPageHandler(rows InvoiceReader, leads LeadSource, opts ...Option) ListInvoicesPageHandler {
	if rows == nil || leads == nil {
		panic("query: NewListInvoicesPageHandler reader and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewListInvoicesPageHandler needs WithPolicy")
	}
	return ListInvoicesPageHandler{rows: rows, leads: leads, customers: customerNames{st.customers}, policy: st.policy, measure: st.scopedListLog, now: st.now}
}

// Count counts the rows Handle pages through, at most limit.
func (h ListInvoicesPageHandler) Count(ctx context.Context, q ListInvoicesPageQuery, limit int) (int, error) {
	read, nobody, err := h.readQuery(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("orders count_invoices: %w", err)
	}
	if nobody {
		return 0, nil
	}
	n, err := h.rows.CountInvoices(ctx, q.TenantID, read, limit)
	if err != nil {
		return 0, fmt.Errorf("orders count_invoices: %w", err)
	}
	return n, nil
}

// readQuery is the filter as the reader binds it; nobody means no invoice can match.
func (h ListInvoicesPageHandler) readQuery(ctx context.Context, q ListInvoicesPageQuery) (InvoiceReadQuery, bool, error) {
	fail := func(err error) (InvoiceReadQuery, bool, error) { return InvoiceReadQuery{}, false, err }
	if q.TenantID.IsZero() {
		return fail(errors.New("tenant id required"))
	}
	f := q.Filter
	read := InvoiceReadQuery{Number: f.Number, NumberSeq: f.NumberSeq, CustomerLeadID: f.CustomerLeadID, Status: f.Status, Sort: f.Sort}
	if f.Number != "" {
		var ok bool
		if read.NumberSeq, ok = trailingSerial(f.Number); !ok {
			return read, true, nil // no invoice number is written without its serial
		}
	}
	if read.Sort == (listquery.Sort{}) {
		read.Sort = defaultInvoiceSort
	}
	policy, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return fail(fmt.Errorf("read the business day: %w", err))
	}
	read.Today = expiry.BusinessDay(h.now(), policy.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	read.IssuedFrom, read.IssuedTo, err = placedRange(ctx, h.policy, q.TenantID, PlacedDays{From: f.IssuedFrom, To: f.IssuedTo})
	if err != nil {
		return fail(err)
	}
	read.LeadIDs, read.RestrictToLeads, err = h.customers.leadFilter(ctx, q.TenantID, f.CustomerText, q.Scope, h.leads, MaxCustomerMatches)
	if err != nil {
		return fail(err)
	}
	return read, read.RestrictToLeads && len(read.LeadIDs) == 0, nil
}

// Handle reads one page (one row more than the page holds, for HasMore).
func (h ListInvoicesPageHandler) Handle(ctx context.Context, q ListInvoicesPageQuery) (pagination.Page[InvoiceRowView], error) {
	empty := pagination.Page[InvoiceRowView]{Items: []InvoiceRowView{}}
	fail := func(err error) (pagination.Page[InvoiceRowView], error) {
		return pagination.Page[InvoiceRowView]{}, fmt.Errorf("orders list_invoices: %w", err)
	}
	started := h.measure.start()
	read, nobody, err := h.readQuery(ctx, q)
	if err != nil {
		return fail(err)
	}
	if nobody {
		if read.RestrictToLeads {
			h.measure.record(ctx, "invoices", q.TenantID, q.Scope, true, 0, started)
		}
		return empty, nil
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListInvoices(ctx, q.TenantID, read, q.Cursor, size+1)
	if err != nil {
		return fail(err)
	}
	h.measure.record(ctx, "invoices", q.TenantID, q.Scope, read.RestrictToLeads, len(read.LeadIDs), started)
	for i := range rows {
		rows[i].derive(read.Today)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersInvoices, q.TenantID), func(v InvoiceRowView) pagination.Cursor {
		return pagination.Cursor{Key: read.Sort.String(), ID: v.ID, SortValue: v.IssuedAt}
	})
	if err != nil {
		return fail(err)
	}
	if page.Items == nil {
		page.Items = []InvoiceRowView{}
	}
	return page, nil
}

// trailingSerial is the serial an invoice number ends in ("INV/26-27/00047" → 47).
func trailingSerial(number string) (int64, bool) {
	seq, err := strconv.ParseInt(number[len(strings.TrimRight(number, "0123456789")):], 10, 64)
	return seq, err == nil && seq > 0
}

// InvoiceFinder loads one invoice.
type InvoiceFinder interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id invoice.ID) (*invoice.Invoice, error)
}

// GetInvoiceQuery selects one invoice by its id.
type GetInvoiceQuery struct {
	TenantID  tenancy.ID
	InvoiceID invoice.ID
	// Scope is the caller's lead scope, judged on the invoice's order.
	Scope leadscope.Scope
}

// GetInvoiceHandler runs the single invoice read.
type GetInvoiceHandler struct {
	orders   OrderLoader
	invoices InvoiceFinder
	notes    CreditNoteLoader
	leads    LeadSource
	now      func() time.Time
}

// NewGetInvoiceHandler wires the handler.
func NewGetInvoiceHandler(orders OrderLoader, invoices InvoiceFinder, notes CreditNoteLoader, leads LeadSource, opts ...Option) GetInvoiceHandler {
	if orders == nil || invoices == nil || notes == nil || leads == nil {
		panic("query: NewGetInvoiceHandler orders, invoices, notes and leads required")
	}
	return GetInvoiceHandler{orders: orders, invoices: invoices, notes: notes, leads: leads, now: newSettings(opts).now}
}

// Handle returns the invoice, or [ErrInvoiceNotFound] (no such invoice, or one outside the scope:
// the two are not told apart).
func (h GetInvoiceHandler) Handle(ctx context.Context, q GetInvoiceQuery) (*InvoiceView, error) {
	inv, err := h.invoices.GetByID(ctx, q.TenantID, q.InvoiceID)
	if errors.Is(err, invoice.ErrNotFound) {
		return nil, ErrInvoiceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("orders get_invoice: %w", err)
	}
	if err := orderVisible(ctx, h.orders, h.leads, q.TenantID, inv.OrderID(), q.Scope); err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			return nil, ErrInvoiceNotFound
		}
		return nil, fmt.Errorf("orders get_invoice: %w", err)
	}
	return invoiceWithNotes(ctx, h.notes, q.TenantID, inv, h.now())
}
