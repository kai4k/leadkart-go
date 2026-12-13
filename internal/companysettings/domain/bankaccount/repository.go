package bankaccount

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists accounts. It owns the transaction of UpdateByID unless the caller's unit of work
// is open on ctx.
type Repository interface {
	// Add stores a new account.
	Add(ctx context.Context, a *Account) error
	// GetByID returns the account or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Account, error)
	// UpdateByID loads the account under a row lock, runs fn and persists when fn answers (true, nil).
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, fn func(*Account) (bool, error)) error
}
