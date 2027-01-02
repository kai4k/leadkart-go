package leadsettings

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Repository persists a company's lead settings, one set each.
type Repository interface {
	// Add stores a company's first settings; ErrExists when it has some.
	Add(ctx context.Context, s *Settings) error

	// UpdateByID loads the company's settings under a row lock, runs fn and stores them; ErrNotFound when it has none.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, fn func(*Settings) error) error

	// GetByTenant reads the company's settings; ErrNotFound when it has none.
	GetByTenant(ctx context.Context, tenantID tenancy.ID) (*Settings, error)

	// GetTenantByWebFormKey is the company whose public form has this key, read across companies; ErrNotFound when none has.
	GetTenantByWebFormKey(ctx context.Context, key string) (tenancy.ID, error)
}
