package material

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every material domain event satisfies.
type Event interface{ isMaterialEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionCreated     = "created"
	ActionUpdated     = "updated"
	ActionDeactivated = "deactivated"
	ActionReactivated = "reactivated"
	ActionMoved       = "stock_moved"
)

// ChangedEvent fires on every change of a material; Action says which.
type ChangedEvent struct {
	MaterialID ID
	TenantID   tenant.ID
	Action     string
	At         time.Time
}

func (ChangedEvent) isMaterialEvent() {}
