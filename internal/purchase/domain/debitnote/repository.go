package debitnote

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no debit note for the (tenant, id) pair (404).
var ErrNotFound = errors.New("debitnote: not found")

// Repository persists [DebitNote] aggregates.
type Repository interface {
	// Add persists a new note and drains its events.
	Add(ctx context.Context, d *DebitNote) error

	// GetByID returns the note or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*DebitNote, error)

	// UpdateByID row-locks the note, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*DebitNote) (bool, error)) error
}
