package supplier

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every supplier domain event satisfies.
type Event interface{ isSupplierEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionCreated     = "created"
	ActionUpdated     = "updated"
	ActionDeactivated = "deactivated"
	ActionReactivated = "reactivated"
)

// ChangedEvent fires on every change of a supplier; Action says which.
type ChangedEvent struct {
	SupplierID ID
	TenantID   tenant.ID
	Action     string
	At         time.Time
}

func (ChangedEvent) isSupplierEvent() {}
