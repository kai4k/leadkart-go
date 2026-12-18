package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// The credit-application list (apply credit plan 2 Task 14): one customer's applications of credit and their
// reversals, one source's or one target's, newest first; plan 1's shape (the purchase list) with the orders kinds. The
// filter's customer is probed for the caller's lead scope before the list is read (ADR 0075): every entry of a
// customer's, a source's or a target's list is that one customer's (an application never sets one customer's credit
// against another's bill), so the probe is the list's whole scope.

// ErrInvalidFilter is the answer for a list asked with filters it does not take (HTTP 400 invalid_filter): the
// credit-application list takes exactly one of party_id, source_id and target_id.
var ErrInvalidFilter = errors.New("orders query: invalid filter")

// ErrCustomerNotFound is the answer for a customer lead that is not there or is outside the caller's lead scope (the same
// answer, ADR 0075): the party of a credit-application list, the customer of a credits read.
var ErrCustomerNotFound = errors.New("orders query: customer not found")

// ErrCreditSourceNotFound and ErrCreditTargetNotFound are the answers for the source or the target a credit-application
// list is of when it is not there or its customer is outside the caller's lead scope (the same answer, ADR 0075).
var (
	ErrCreditSourceNotFound = errors.New("orders query: credit source not found")
	ErrCreditTargetNotFound = errors.New("orders query: credit target not found")
)

// CreditApplicationFilter names what the list is of: one customer's entries (PartyID), one source's (SourceID: a
// receipt, an opening credit or an invoice) or one target's (TargetID: an invoice or an opening bill). Exactly one is
// set: each is its own statement on its own index, never a catch-all.
type CreditApplicationFilter struct {
	PartyID  string
	SourceID string
	TargetID string
}

// set counts the filters given.
func (f CreditApplicationFilter) set() int {
	n := 0
	for _, v := range []string{f.PartyID, f.SourceID, f.TargetID} {
		if v != "" {
			n++
		}
	}
	return n
}

// CreditApplicationRow is one entry of the list: an application, or a reversal (ReversesID set) undoing one. Its
// documents' numbers are as people know them (RCT-0001, an invoice's number, an opening's own, maybe empty), filled for
// the page's rows only.
type CreditApplicationRow struct {
	ID           string
	PartyID      string
	SourceKind   creditapplication.SourceKind
	SourceID     string
	SourceNumber string
	TargetKind   creditapplication.TargetKind
	TargetID     string
	TargetNumber string
	AmountPaise  int64
	AppliedOn    time.Time
	ReversesID   string
	ReversedByID string
	Reason       string
	CreatedAt    time.Time
	Author       creditapplication.Author
}

// CreditDocument names one document an application names: its kind (a source's or a target's) and its id.
type CreditDocument struct {
	Kind string
	ID   string
}

// CreditApplicationReader is the read port behind the list, declared with its consumer.
type CreditApplicationReader interface {
	// ListCreditApplications returns the filter's entries newest first, by (created_at, id) before cursor, at most limit,
	// without their documents' numbers.
	ListCreditApplications(ctx context.Context, tenantID tenant.ID, f CreditApplicationFilter, cursor pagination.Cursor, limit int) ([]CreditApplicationRow, error)
	// CreditDocumentNumbers returns each named document's number as people know it: a receipt's RCT-0001, an invoice's
	// number, an opening's own (maybe empty). A document not there is absent.
	CreditDocumentNumbers(ctx context.Context, tenantID tenant.ID, docs []CreditDocument) (map[CreditDocument]string, error)
}

// ListCreditApplicationsQuery is the input of GET /orders/credit-applications.
type ListCreditApplicationsQuery struct {
	TenantID tenant.ID
	Filter   CreditApplicationFilter
	Cursor   pagination.Cursor
	PageSize int
	Scope    leadscope.Scope
}

// ListCreditApplicationsHandler lists credit applications and their reversals, newest first, in the caller's lead scope.
type ListCreditApplicationsHandler struct {
	rows     CreditApplicationReader
	receipts ReceiptLoader
	balances creditapplication.BalanceReader
	leads    LeadSource
}

// NewListCreditApplicationsHandler wires the handler. Every reader is required: the receipts and the balances find a
// source's or a target's customer for the scope probe.
func NewListCreditApplicationsHandler(rows CreditApplicationReader, receipts ReceiptLoader, balances creditapplication.BalanceReader,
	leads LeadSource) ListCreditApplicationsHandler {
	if rows == nil || receipts == nil || balances == nil || leads == nil {
		panic("query: NewListCreditApplicationsHandler needs the rows, the receipts, the balances and the leads")
	}
	return ListCreditApplicationsHandler{rows: rows, receipts: receipts, balances: balances, leads: leads}
}

// Handle returns one page: ErrInvalidFilter unless exactly one filter is set, then the filter's not-found when its
// customer is not there or outside the caller's scope, before anything is listed.
func (h ListCreditApplicationsHandler) Handle(ctx context.Context, q ListCreditApplicationsQuery) (pagination.Page[CreditApplicationRow], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[CreditApplicationRow]{}, errors.New("orders list_credit_applications: tenant id required")
	}
	if q.Filter.set() != 1 {
		return pagination.Page[CreditApplicationRow]{}, fmt.Errorf("%w: exactly one of party_id, source_id, target_id", ErrInvalidFilter)
	}
	if err := h.inScope(ctx, q); err != nil {
		return pagination.Page[CreditApplicationRow]{}, err
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListCreditApplications(ctx, q.TenantID, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[CreditApplicationRow]{}, fmt.Errorf("orders list_credit_applications: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersCreditApplications, q.TenantID), func(r CreditApplicationRow) pagination.Cursor {
		return pagination.Cursor{SortValue: r.CreatedAt, ID: r.ID}
	})
	if err != nil {
		return pagination.Page[CreditApplicationRow]{}, fmt.Errorf("orders list_credit_applications: %w", err)
	}
	if page.Items == nil {
		page.Items = []CreditApplicationRow{}
	}
	if err := h.number(ctx, q.TenantID, page.Items); err != nil {
		return pagination.Page[CreditApplicationRow]{}, fmt.Errorf("orders list_credit_applications: %w", err)
	}
	return page, nil
}

// inScope is the probe of the filter's customer: the party itself (known to the company, and in the caller's scope),
// or the customer of the source or the target (a document there, of a customer in the caller's scope).
func (h ListCreditApplicationsHandler) inScope(ctx context.Context, q ListCreditApplicationsQuery) error {
	tid := tenancy.ID(q.TenantID)
	if q.Filter.PartyID != "" {
		found, visible, err := LeadAccess(ctx, q.Scope, h.leads, tid, q.Filter.PartyID)
		if err != nil {
			return fmt.Errorf("orders list_credit_applications: scope: %w", err)
		}
		if !found || !visible {
			return ErrCustomerNotFound
		}
		return nil
	}
	id, notFound, receiptToo := q.Filter.TargetID, ErrCreditTargetNotFound, false
	if q.Filter.SourceID != "" {
		id, notFound, receiptToo = q.Filter.SourceID, ErrCreditSourceNotFound, true
	}
	customer, found, err := h.customerOf(ctx, q.TenantID, id, receiptToo)
	if err != nil {
		return fmt.Errorf("orders list_credit_applications: the document's customer: %w", err)
	}
	if !found {
		return notFound
	}
	visible, err := leadVisible(ctx, q.Scope, h.leads, tid, customer)
	if err != nil {
		return fmt.Errorf("orders list_credit_applications: scope: %w", err)
	}
	if !visible {
		return notFound
	}
	return nil
}

// customerOf is the customer of the document id names: a receipt (when receiptToo: a source may be one), else an
// invoice or an opening receivable. The id is a UUIDv7, so it names one document at most.
func (h ListCreditApplicationsHandler) customerOf(ctx context.Context, tid tenant.ID, id string, receiptToo bool) (string, bool, error) {
	if receiptToo {
		r, err := h.receipts.GetByID(ctx, tid, receipt.ID(id))
		switch {
		case err == nil:
			return r.CustomerLeadID(), true, nil
		case !errors.Is(err, receipt.ErrNotFound):
			return "", false, err
		}
	}
	refs := []creditapplication.DocRef{{Kind: creditapplication.TargetInvoice, ID: id}, {Kind: creditapplication.TargetOpening, ID: id}}
	// the documents' customers only: their dates are never read here, so the business day's offset does not matter
	seen, err := h.balances.Balances(ctx, tid, 0, refs)
	if err != nil {
		return "", false, err
	}
	for _, ref := range refs {
		if b, ok := seen[ref]; ok {
			return b.PartyID, true, nil
		}
	}
	return "", false, nil
}

// number fills the numbers of the page's documents, each document read once (never the row read past the page).
func (h ListCreditApplicationsHandler) number(ctx context.Context, tid tenant.ID, rows []CreditApplicationRow) error {
	if len(rows) == 0 {
		return nil
	}
	docs := make([]CreditDocument, 0, 2*len(rows))
	named := make(map[CreditDocument]bool, 2*len(rows))
	for _, r := range rows {
		for _, d := range []CreditDocument{{Kind: string(r.SourceKind), ID: r.SourceID}, {Kind: string(r.TargetKind), ID: r.TargetID}} {
			if !named[d] {
				named[d] = true
				docs = append(docs, d)
			}
		}
	}
	numbers, err := h.rows.CreditDocumentNumbers(ctx, tid, docs)
	if err != nil {
		return fmt.Errorf("the documents' numbers: %w", err)
	}
	for i := range rows {
		rows[i].SourceNumber = numbers[CreditDocument{Kind: string(rows[i].SourceKind), ID: rows[i].SourceID}]
		rows[i].TargetNumber = numbers[CreditDocument{Kind: string(rows[i].TargetKind), ID: rows[i].TargetID}]
	}
	return nil
}
