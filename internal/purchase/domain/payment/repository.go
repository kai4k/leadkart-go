package payment

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no payment for the (tenant, id) pair (404).
var ErrNotFound = errors.New("payment: not found")

// Repository persists [Payment] aggregates. Append-only: a payment is written once, and a mistake is
// corrected by a new document, never by an edit (no UpdateByID, like the Orders payment receipt).
type Repository interface {
	// Add persists a new payment and drains its events.
	Add(ctx context.Context, p *Payment) error

	// GetByID returns the payment or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Payment, error)
}
