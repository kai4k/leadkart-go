package jobwork

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound — no challan for the (tenant, id) pair (404).
var ErrNotFound = errors.New("jobwork: not found")

// Repository persists [Challan] aggregates.
type Repository interface {
	// Add persists a new challan and drains its events.
	Add(ctx context.Context, c *Challan) error

	// GetByID returns the challan or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Challan, error)

	// UpdateByID row-locks the challan, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Challan) (bool, error)) error
}
