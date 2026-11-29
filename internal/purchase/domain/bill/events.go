package bill

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every bill domain event satisfies.
type Event interface{ isBillEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionPosted           = "posted"
	ActionVarianceAccepted = "variance_accepted"
	ActionPaid             = "paid"
	ActionDebited          = "debited"
)

// ChangedEvent fires on every change of a bill; Action says which.
type ChangedEvent struct {
	BillID     ID
	TenantID   tenant.ID
	SupplierID string
	Action     string
	At         time.Time
}

func (ChangedEvent) isBillEvent() {}

// ErrNotFound — no bill for the (tenant, id) pair (404).
var ErrNotFound = errors.New("bill: not found")

// ErrDuplicate — the supplier's invoice was already entered in this fiscal year (409 duplicate_bill).
var ErrDuplicate = errors.New("bill: this supplier invoice was already entered")

// Repository persists [Bill] aggregates.
type Repository interface {
	// Add persists a new bill and drains its events. [ErrDuplicate] on the unique invoice key.
	Add(ctx context.Context, b *Bill) error

	// GetByID returns the bill or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Bill, error)

	// UpdateByID row-locks the bill, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*Bill) (bool, error)) error
}
