package purchaseorder

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every purchase-order domain event satisfies.
type Event interface{ isPurchaseOrderEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionCreated     = "created"
	ActionEdited      = "edited"
	ActionPlaced      = "placed"
	ActionReceived    = "received"
	ActionShortClosed = "short_closed"
	ActionCancelled   = "cancelled"
)

// ChangedEvent fires on every change of a purchase order; Action says which.
type ChangedEvent struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	Action     string
	At         time.Time
}

func (ChangedEvent) isPurchaseOrderEvent() {}

// ErrNotFound — no purchase order for the (tenant, id) pair (404).
var ErrNotFound = errors.New("purchaseorder: not found")

// Repository persists [PurchaseOrder] aggregates.
type Repository interface {
	// Add persists a new order and drains its events.
	Add(ctx context.Context, po *PurchaseOrder) error

	// GetByID returns the order or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*PurchaseOrder, error)

	// UpdateByID row-locks the order, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*PurchaseOrder) (bool, error)) error
}
