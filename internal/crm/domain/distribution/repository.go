package distribution

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists a company's rules, one set each.
type Repository interface {
	// Add stores a company's first rule set.
	Add(ctx context.Context, r *Rules) error

	// UpdateByID loads the company's rules under a row lock, runs fn and stores them when fn answers true; ErrNotFound when the
	// company has none.
	UpdateByID(ctx context.Context, tenantID tenant.ID, fn func(*Rules) (bool, error)) error

	// GetByTenant reads the company's rules; ErrNotFound when it has none.
	GetByTenant(ctx context.Context, tenantID tenant.ID) (*Rules, error)
}
