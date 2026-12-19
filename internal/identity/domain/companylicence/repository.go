package companylicence

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository stores licences, always within one company.
type Repository interface {
	// Add stores a new licence: [ErrLimit] when the company already keeps [MaxPerCompany],
	// [ErrDuplicate] when it keeps the number already.
	Add(ctx context.Context, l *Licence) error
	// UpdateByID loads the licence under a row lock, applies updateFn and stores it when it reports true:
	// [ErrNotFound], [ErrDuplicate], or updateFn's error.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, updateFn func(*Licence) (bool, error)) error
	// GetByID returns the licence or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Licence, error)
	// ListByTenant returns the company's licences, oldest first: at most [MaxPerCompany].
	ListByTenant(ctx context.Context, tenantID tenant.ID) ([]*Licence, error)
}
