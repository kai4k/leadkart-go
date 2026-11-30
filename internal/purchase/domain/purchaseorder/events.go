package purchaseorder

import (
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
