package documentsettings

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists [Settings].
type Repository interface {
	// GetByID answers the company's stored settings, or the defaults at version 0 when it has saved
	// none; it never answers "not found".
	GetByID(ctx context.Context, tenantID tenant.ID) (*Settings, error)

	// UpdateByID runs mutator under a row lock on the company's settings (the row is created at
	// version 0 when absent), in one transaction. (true, nil) persists; (false, nil) is a no-op; an
	// error rolls back.
	UpdateByID(ctx context.Context, tenantID tenant.ID, mutator func(*Settings) (bool, error)) error
}
