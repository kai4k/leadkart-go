package creditnote

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// ErrNotFound — no row for the supplied (tenantID, id). Map to HTTP 404.
var ErrNotFound = errors.New("creditnote: not found")

// ErrCancellationAlreadyExists — a CancellationNote already exists for
// the supplied invoice. Partial unique index `(tenant_id, invoice_id)
// WHERE kind = 'cancellation_note'` catches this. CreditNotes (post-
// delivery returns) can stack multiply, so no equivalent ban for them.
var ErrCancellationAlreadyExists = errors.New("creditnote: cancellation note already exists for invoice")

// Repository persists [CreditNote] aggregates. APPEND-ONLY — no
// UpdateByID.
//
// arch-test:append-only table=orders.credit_notes — issued once, immutable (ADR 0063 §3).
type Repository interface {
	// Add persists a brand-new CreditNote. Returns
	// [ErrCancellationAlreadyExists] when the partial unique index
	// catches a second CancellationNote on the same invoice.
	Add(ctx context.Context, c *CreditNote) error

	// GetByID returns the aggregate or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*CreditNote, error)

	// ListByInvoice returns every CreditNote attached to the supplied
	// Invoice in issue order. Empty list (not error) when none exist.
	ListByInvoice(ctx context.Context, tenantID tenancy.ID, invoiceID invoice.ID) ([]*CreditNote, error)

	// ListByOpeningReceivable is [Repository.ListByInvoice] for the notes on one opening bill.
	ListByOpeningReceivable(ctx context.Context, tenantID tenancy.ID, openingID openingreceivable.ID) ([]*CreditNote, error)
}

// RestockRepository moves the wait of a note's returned goods; the note itself never changes.
type RestockRepository interface {
	// UpdateRestock locks the note's restock, applies fn and stores it when fn reports a change. A note that is not there,
	// or takes nothing back, is [ErrNotFound].
	UpdateRestock(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*Restock) (bool, error)) error
}
