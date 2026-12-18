package receipteffect

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — the receipt's cancel has no recorded order step.
var ErrNotFound = errors.New("receipteffect: not found")

// ErrAlreadyRecorded — the receipt's order step has its outcome already (the (tenant, receipt) key).
var ErrAlreadyRecorded = errors.New("receipteffect: already recorded")

// Repository persists [Effect]s. An outcome is written once and never changed or deleted.
//
// arch-test:append-only table=orders.receipt_order_effects — a receipt cancel's order step is recorded once; a redelivery reads it back (ADR 0086).
type Repository interface {
	// Add writes the outcome in the order's transaction on ctx; a second outcome for one receipt is [ErrAlreadyRecorded].
	Add(ctx context.Context, e *Effect) error
	// GetByID returns the outcome of the receipt's cancel, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, receiptID ID) (*Effect, error)
}

// DismissalWriter persists [Dismissal]s: a failed notice is dismissed once, the failed outcome never touched.
//
// arch-test:append-only table=orders.receipt_effect_dismissals — a person's word on a failed notice is written once, never changed or deleted (ADR 0071).
type DismissalWriter interface {
	// Add writes the dismissal in the transaction on ctx; a second one for the receipt is [ErrAlreadyDismissed].
	Add(ctx context.Context, d Dismissal) error
}
