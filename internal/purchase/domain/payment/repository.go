package payment

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no payment for the (tenant, id) pair (404).
var ErrNotFound = errors.New("payment: not found")

// ErrDuplicateReference — a live (not cancelled) payment of the company already carries this non-empty reference (UTR,
// cheque number; trimmed, compared exactly): 409 payment_duplicate_reference, as a customer receipt's repeat is. A
// cancelled payment's reference does not count, so a payment keyed wrong is cancelled and recorded again. Refused by
// the payment's insert alone, so it answers after every other refusal of the write.
var ErrDuplicateReference = errors.New("payment: this reference is already recorded")

// Repository persists [Payment] aggregates. A payment's facts are written once; only its on-account amount
// moves later, as its credit is applied or an application reversed, and it may be cancelled once.
type Repository interface {
	// Add persists a new payment and drains its events. [ErrDuplicateReference] on the company's unique non-empty
	// reference.
	Add(ctx context.Context, p *Payment) error

	// GetByID returns the payment or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Payment, error)

	// UpdateByID row-locks the payment, runs mutator, persists its on-account amount, its cancellation and its
	// version and drains events when it returns (true, nil); (false, nil) is a no-op; an error rolls back. Joins a
	// surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Payment) (bool, error)) error
}
