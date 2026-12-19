package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// ErrReceivableNotFound is the answer for an invoice with no open row in the caller's scope
// (it does not exist, or it is outside the caller's lead scope: the same answer, ADR 0075).
var ErrReceivableNotFound = receivable.ErrNotFound

// The documents a receivable is for (orders.receivables.document_kind, migration 20261210040001).
const (
	DocumentInvoice = "invoice"
	DocumentOpening = "opening" // an opening receivable: what the customer owed at the cut-over
)

// ReceivableView is one document's receivable as the list and detail show it: an invoice's, or an
// opening receivable's (the list only). The first block is stored; the second is derived on the
// company's business date by [receivable.StatusOf].
type ReceivableView struct {
	// DocumentKind is [DocumentInvoice] or [DocumentOpening]; DocumentID the invoice's or the opening
	// receivable's id. An opening has no InvoiceID or OrderID; an invoice no OpeningReceivableID.
	DocumentKind        string
	DocumentID          string
	InvoiceID           string
	OrderID             string
	OpeningReceivableID string
	CustomerLeadID      string
	// CustomerName and CustomerPhoneE164 are the lead's contact, filled by the handler.
	CustomerName      string
	CustomerPhoneE164 string
	InvoiceNumber     string
	IssuedAt          time.Time
	DueOn             time.Time
	BilledPaise       int64
	ReceivedPaise     int64
	CreditedPaise     int64
	WrittenOffPaise   int64
	ChargesPaise      int64 // bounce charges owed on top of the bill (GOR-M14)
	OutstandingPaise  int64
	// AppliedInPaise is the customer credit applied to the document (the applications naming it
	// as their target, net of reversals); AppliedOutPaise is the document's own credit used (its applied_out: an
	// overpaid invoice or an opening credit as a source). OutstandingPaise is the stored outstanding, already net of
	// both. CustomerCreditToApplyPaise is what stands to the customer's credit and is not yet applied
	// (orders.customer_credit_to_apply_paise), read for each listed row and once for the single read.
	AppliedInPaise             int64
	AppliedOutPaise            int64
	CustomerCreditToApplyPaise int64
	// Settling is true for an invoice whose order is cancelled and has no settlement yet: frozen, neither a target nor a
	// source of credit (the writes answer 409 order_settling).
	Settling       bool
	InChequesPaise int64
	LastRemindedAt *time.Time

	Status      receivable.Status
	DaysPastDue int
	Bucket      receivable.Bucket
}

// ReminderView is one entry of an invoice's reminder log.
type ReminderView struct {
	ID         string
	InvoiceID  string
	Channel    string
	Note       string
	RemindedBy string
	RemindedAt time.Time
}

// ReceivableFilter narrows the open receivables. Every field is off at its zero value.
type ReceivableFilter struct {
	CustomerLeadID string
	// DueFrom / DueTo bound due_on, both inclusive; nil = unbounded.
	DueFrom, DueTo *time.Time
	// RestrictToLeads limits the list to the customers in LeadIDs (possibly none); the handler
	// sets it from the caller's lead scope.
	RestrictToLeads bool
	LeadIDs         []string
	// MissingBillNumber narrows to the opening bills imported without a number (?missing=bill_number).
	MissingBillNumber bool
}

// ReceivableReader is the read side of the receivables projection, declared with its consumer.
type ReceivableReader interface {
	// ListOpen returns open receivables (stored outstanding > 0: net of the credit applied), invoices and
	// opening receivables, by (due_on, document_id) after cursor, at most limit.
	ListOpen(ctx context.Context, tenantID tenant.ID, filter ReceivableFilter, cursor pagination.Cursor, limit int) ([]ReceivableView, error)
	// Get returns one receivable, paid or open, or [ErrReceivableNotFound].
	Get(ctx context.Context, tenantID tenant.ID, invoiceID string) (ReceivableView, error)
	// Reminders returns the invoice's reminder log, newest first.
	Reminders(ctx context.Context, tenantID tenant.ID, invoiceID string) ([]ReminderView, error)
}

// businessToday is the company's business date and its "due soon" window, read once per request.
func businessToday(ctx context.Context, policy PolicyReader, tid tenant.ID, now time.Time) (today time.Time, dueSoonDays int, err error) {
	if policy == nil {
		return time.Time{}, 0, errors.New("receivables need the commerce policy wired")
	}
	p, err := policy.ReadPolicy(ctx, tid)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("read the business day: %w", err)
	}
	// policy-reads: credit.due_soon_days
	return expiry.BusinessDay(now, p.Policy.Expiry.BusinessDayUTCOffsetMinutes), p.Policy.Credit.DueSoonDays, nil
}

func (v *ReceivableView) derive(today time.Time, dueSoonDays int) {
	v.Status = receivable.StatusOf(v.DueOn, v.OutstandingPaise, today, dueSoonDays)
	v.DaysPastDue = receivable.DaysPastDue(v.DueOn, today)
	v.Bucket = receivable.BucketOf(v.DaysPastDue)
}

// intersect narrows the inclusive due-date range [from, to] by [nf, nt].
func intersect(from, to, nf, nt *time.Time) (*time.Time, *time.Time) {
	if nf != nil && (from == nil || nf.After(*from)) {
		from = nf
	}
	if nt != nil && (to == nil || nt.Before(*to)) {
		to = nt
	}
	return from, to
}

// ListReceivablesPageQuery is the cursor-paginated list of what customers owe.
type ListReceivablesPageQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
	// Status and Bucket narrow by due status and ageing bucket ("" = all). The port validates them.
	Status         receivable.Status
	Bucket         receivable.Bucket
	CustomerLeadID string
	// Customer is a starts-with match on the customer's contact name ("" = every customer).
	Customer string
	Scope    leadscope.Scope
	// Missing narrows to the rows with that gap ("" = every row): bill_number, the opening bills imported
	// without a number, the only gap a receivable has. Another value is [ErrInvalidMissingFilter].
	Missing string
}

// ErrInvalidMissingFilter is a ?missing= value that names no gap of a receivable (HTTP 400
// invalid_missing_filter, the code every module's ?missing= answers).
var ErrInvalidMissingFilter = errors.New("orders query: invalid missing filter")

// ListReceivablesPageHandler returns a keyset page of open receivables, oldest due date first.
type ListReceivablesPageHandler struct {
	rows      ReceivableReader
	leads     LeadSource
	measure   scopedListLog
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewListReceivablesPageHandler wires the handler. The policy option is required: the business
// date and the due-soon window come from it.
func NewListReceivablesPageHandler(rows ReceivableReader, leads LeadSource, opts ...Option) ListReceivablesPageHandler {
	if rows == nil || leads == nil {
		panic("query: NewListReceivablesPageHandler reader and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewListReceivablesPageHandler needs WithPolicy")
	}
	return ListReceivablesPageHandler{rows: rows, leads: leads, measure: st.scopedListLog, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// Handle reads one page (one row more than the page holds, for HasMore).
func (h ListReceivablesPageHandler) Handle(ctx context.Context, q ListReceivablesPageQuery) (pagination.Page[ReceivableView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[ReceivableView]{}, errors.New("orders list_receivables: tenant id required")
	}
	if q.Missing != "" && q.Missing != openingreceivable.FieldBillNumber {
		return pagination.Page[ReceivableView]{}, fmt.Errorf("%w: %q", ErrInvalidMissingFilter, q.Missing)
	}
	today, soon, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return pagination.Page[ReceivableView]{}, fmt.Errorf("orders list_receivables: %w", err)
	}
	var from, to *time.Time
	if q.Status != "" {
		from, to = receivable.DueRangeOfStatus(q.Status, today, soon)
	}
	if q.Bucket != "" {
		bf, bt := receivable.DueRange(q.Bucket, today)
		from, to = intersect(from, to, bf, bt)
	}
	if from != nil && to != nil && from.After(*to) {
		return pagination.Page[ReceivableView]{Items: []ReceivableView{}}, nil
	}
	started := h.measure.start()
	leadIDs, restricted, err := h.customers.leadFilter(ctx, q.TenantID, q.Customer, q.Scope, h.leads, MaxCustomerMatches)
	if err != nil {
		return pagination.Page[ReceivableView]{}, fmt.Errorf("orders list_receivables: %w", err)
	}
	if restricted && len(leadIDs) == 0 {
		h.measure.record(ctx, "receivables", q.TenantID, q.Scope, restricted, 0, started)
		return pagination.Page[ReceivableView]{Items: []ReceivableView{}}, nil
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListOpen(ctx, q.TenantID, ReceivableFilter{
		CustomerLeadID: q.CustomerLeadID, DueFrom: from, DueTo: to, RestrictToLeads: restricted, LeadIDs: leadIDs,
		MissingBillNumber: q.Missing == openingreceivable.FieldBillNumber,
	}, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ReceivableView]{}, fmt.Errorf("orders list_receivables: %w", err)
	}
	h.measure.record(ctx, "receivables", q.TenantID, q.Scope, restricted, len(leadIDs), started)
	for i := range rows {
		rows[i].derive(today, soon)
	}
	if err := fillReceivableCustomers(ctx, h.customers, q.TenantID, rows); err != nil {
		return pagination.Page[ReceivableView]{}, fmt.Errorf("orders list_receivables: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersReceivables, q.TenantID), func(v ReceivableView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.DueOn, ID: v.DocumentID}
	})
	if err != nil {
		return pagination.Page[ReceivableView]{}, err
	}
	if page.Items == nil {
		page.Items = []ReceivableView{}
	}
	return page, nil
}

func fillReceivableCustomers(ctx context.Context, c customerNames, tid tenant.ID, rows []ReceivableView) error {
	return fill(ctx, c, tid, rows,
		func(v *ReceivableView) string { return v.CustomerLeadID },
		func(v *ReceivableView, k leadcontact.Contact) {
			v.CustomerName, v.CustomerPhoneE164 = k.Name, k.PhoneE164
		})
}

// GetReceivableQuery selects one invoice's receivable under the caller's lead scope.
type GetReceivableQuery struct {
	TenantID  tenant.ID
	InvoiceID string
	Scope     leadscope.Scope
}

// ReceivableDetail is a receivable with its reminder log.
type ReceivableDetail struct {
	Receivable ReceivableView
	Reminders  []ReminderView
}

// GetReceivableHandler reads one receivable and its reminders.
type GetReceivableHandler struct {
	rows      ReceivableReader
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetReceivableHandler wires the handler (WithPolicy required).
func NewGetReceivableHandler(rows ReceivableReader, leads LeadSource, opts ...Option) GetReceivableHandler {
	if rows == nil || leads == nil {
		panic("query: NewGetReceivableHandler reader and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetReceivableHandler needs WithPolicy")
	}
	return GetReceivableHandler{rows: rows, leads: leads, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// Handle returns the detail, or [ErrReceivableNotFound] when the invoice is unknown or its
// customer is outside the caller's scope.
func (h GetReceivableHandler) Handle(ctx context.Context, q GetReceivableQuery) (ReceivableDetail, error) {
	v, err := h.visible(ctx, q)
	if err != nil {
		return ReceivableDetail{}, err
	}
	today, soon, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return ReceivableDetail{}, fmt.Errorf("orders get_receivable: %w", err)
	}
	v.derive(today, soon)
	one := []ReceivableView{v}
	if err := fillReceivableCustomers(ctx, h.customers, q.TenantID, one); err != nil {
		return ReceivableDetail{}, fmt.Errorf("orders get_receivable: %w", err)
	}
	reminders, err := h.rows.Reminders(ctx, q.TenantID, q.InvoiceID)
	if err != nil {
		return ReceivableDetail{}, fmt.Errorf("orders get_receivable: reminders: %w", err)
	}
	return ReceivableDetail{Receivable: one[0], Reminders: reminders}, nil
}

// visible reads the receivable row and checks its customer is in the caller's lead scope.
func (h GetReceivableHandler) visible(ctx context.Context, q GetReceivableQuery) (ReceivableView, error) {
	if q.TenantID.IsZero() || q.InvoiceID == "" {
		return ReceivableView{}, errors.New("orders get_receivable: tenant and invoice id required")
	}
	v, err := h.rows.Get(ctx, q.TenantID, q.InvoiceID)
	if err != nil {
		return ReceivableView{}, err
	}
	ok, err := leadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), v.CustomerLeadID)
	if err != nil {
		return ReceivableView{}, fmt.Errorf("orders get_receivable: scope: %w", err)
	}
	if !ok {
		return ReceivableView{}, ErrReceivableNotFound
	}
	return v, nil
}

// InScope is the light scope probe a write runs first (RCV-M5): the row and the lead scope only, no
// policy, customer names or reminder log. [ErrReceivableNotFound] when unknown or out of scope.
func (h GetReceivableHandler) InScope(ctx context.Context, q GetReceivableQuery) error {
	_, err := h.visible(ctx, q)
	return err
}
