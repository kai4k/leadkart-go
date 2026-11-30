package bill

import (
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
