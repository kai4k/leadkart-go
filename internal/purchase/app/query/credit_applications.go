package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// CreditApplicationFilter names what the credit-application list is of: one supplier's entries (PartyID), one
// source's (SourceID) or one target's (TargetID). Exactly one is set: each is its own statement on its own index,
// never a catch-all.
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

// CreditApplicationRow is one entry of the list: an application, or a reversal (ReversesID set) undoing one. The
// numbers of its source and target are read by their documents' keys: SourceSeq is a payment's or a debit note's
// number in its company series, SourceRef an opening payable's own number; TargetRef is a bill's invoice number or
// an opening payable's number.
type CreditApplicationRow struct {
	ID           string
	PartyID      string
	SourceKind   creditapplication.SourceKind
	SourceID     string
	SourceSeq    int64
	SourceRef    string
	TargetKind   creditapplication.TargetKind
	TargetID     string
	TargetRef    string
	AmountPaise  int64
	AppliedOn    time.Time
	ReversesID   string
	ReversedByID string
	Reason       string
	CreatedAt    time.Time
	Author       creditapplication.Author
}

// CreditApplicationReader is the read port behind the credit-application list.
type CreditApplicationReader interface {
	ListPage(ctx context.Context, tenantID tenant.ID, f CreditApplicationFilter, p Page) (pagination.Page[CreditApplicationRow], error)
}

// ListCreditApplicationsQuery is the input of GET /purchase/credit-applications.
type ListCreditApplicationsQuery struct {
	TenantID tenant.ID
	Filter   CreditApplicationFilter
	Page     Page
}

// ListCreditApplicationsHandler lists credit applications and their reversals, newest first.
type ListCreditApplicationsHandler struct{ r CreditApplicationReader }

// NewListCreditApplicationsHandler wires the handler.
func NewListCreditApplicationsHandler(r CreditApplicationReader) ListCreditApplicationsHandler {
	return ListCreditApplicationsHandler{r: r}
}

// Handle returns one page; ErrInvalidFilter unless exactly one of the filters is set.
func (h ListCreditApplicationsHandler) Handle(ctx context.Context, q ListCreditApplicationsQuery) (pagination.Page[CreditApplicationRow], error) {
	if q.Filter.set() != 1 {
		return pagination.Page[CreditApplicationRow]{}, fmt.Errorf("%w: exactly one of party_id, source_id, target_id", ErrInvalidFilter)
	}
	return h.r.ListPage(ctx, q.TenantID, q.Filter, q.Page)
}
