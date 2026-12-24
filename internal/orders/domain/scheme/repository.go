package scheme

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Repository persists [Scheme] aggregates.
type Repository interface {
	// Add persists a new scheme with its customers.
	Add(ctx context.Context, s *Scheme) error

	// GetByID returns the scheme with its customers, or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Scheme, error)

	// ListByIDs returns the schemes found, by id, with their customers; unknown ids are absent.
	ListByIDs(ctx context.Context, tenantID tenancy.ID, ids []ID) (map[ID]*Scheme, error)

	// UpdateByID runs mutator against the row-locked scheme; (true, nil) persists it.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, mutator func(*Scheme) (bool, error)) error
}
