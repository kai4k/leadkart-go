package targetplan

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository stores plans.
type Repository interface {
	// UpdateByID locks one stored plan and lets fn change it; fn returns true to persist the
	// change (and its history row). A plan that does not exist is [ErrNotFound].
	UpdateByID(ctx context.Context, tenantID tenant.ID, id string, fn func(*Plan) (bool, error)) error
	// UpdateByPeriod locks the plans of members for one month, gives fn a map holding a plan
	// for EVERY asked member (a member without a stored plan gets an empty one at version 0),
	// and persists the plans fn changed ([Plan.TakeChange] non-nil) with their history rows,
	// all in one transaction. fn returns false (or an error) to persist nothing.
	UpdateByPeriod(ctx context.Context, tenantID tenant.ID, period Period, members []membership.ID,
		fn func(plans map[membership.ID]*Plan) (bool, error)) error
}
