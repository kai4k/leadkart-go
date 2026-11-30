package payment

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no payment for the (tenant, id) pair (404).
var ErrNotFound = errors.New("payment: not found")

// Repository persists [Payment] aggregates. A payment's facts are written once and a mistake is
// corrected by a new document; only its allocations move later, when money held on account is set
// against bills ([Payment.ApplyAdvance]).
type Repository interface {
	// Add persists a new payment and drains its events.
	Add(ctx context.Context, p *Payment) error

	// GetByID returns the payment or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Payment, error)

	// UpdateByID row-locks the payment, runs mutator, persists its allocations and drains events when it
	// returns (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Payment) (bool, error)) error
}
