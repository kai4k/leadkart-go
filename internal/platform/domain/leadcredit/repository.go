package leadcredit

import (
	"context"
	"errors"
)

// ErrNotFound is returned by GetByTenant when no LeadCredit row exists.
var ErrNotFound = errors.New("leadcredit: not found")

// ErrConflict is an optimistic-concurrency conflict: an update matched 0 rows because the
// version drifted from the loaded value, or an Add found the tenant's row already there. The
// command handler retries up to 3 times with jitter before surfacing HTTP 409 (ADR 0059).
var ErrConflict = errors.New("leadcredit: optimistic conflict")

// Repository persists LeadCredit aggregates under optimistic concurrency (ADR 0059): the
// handler knows whether it creates the tenant's row (Add) or changes it (UpdateByID), and
// retries on [ErrConflict]. Each write drains the aggregate's events to the outbox in its tx.
type Repository interface {
	// GetByTenant returns the row or [ErrNotFound].
	GetByTenant(ctx context.Context, tenantID TenantID) (*LeadCredit, error)

	// Add stores the tenant's first row; [ErrConflict] when the tenant already has one (a
	// concurrent Add won), and nothing is written.
	Add(ctx context.Context, l *LeadCredit) error

	// UpdateByID loads the tenant's row and runs updateFn; on (true, nil) it writes the new
	// state under WHERE version = $loaded, so a write that moved the row since the load is
	// [ErrConflict] (nothing written). (false, nil) writes nothing; an error is returned as is.
	// [ErrNotFound] when the tenant has no row.
	UpdateByID(ctx context.Context, tenantID TenantID, updateFn func(l *LeadCredit) (bool, error)) error
}
