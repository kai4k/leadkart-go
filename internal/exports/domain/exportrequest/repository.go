package exportrequest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Repository stores requests; every write publishes the aggregate's events in the same transaction.
type Repository interface {
	// Add stores a new request under Admit's rule, one member at a time: it returns the id of the
	// identical pending request instead, when there is one.
	Add(ctx context.Context, r *ExportRequest) (ID, error)
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*ExportRequest, error)
	// Update loads the request under a row lock, applies fn and stores the result.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, fn func(*ExportRequest) error) error
}
