package payment

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no payment for the (tenant, id) pair (404).
var ErrNotFound = errors.New("payment: not found")

// Repository persists [Payment] aggregates. A payment's facts are written once; only its on-account amount
// moves later, as its credit is applied or an application reversed, and it may be cancelled once.
type Repository interface {
	// Add persists a new payment and drains its events.
	Add(ctx context.Context, p *Payment) error

	// GetByID returns the payment or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Payment, error)

	// UpdateByID row-locks the payment, runs mutator, persists its on-account amount, its cancellation and its
	// version and drains events when it returns (true, nil); (false, nil) is a no-op; an error rolls back. Joins a
	// surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Payment) (bool, error)) error
}
