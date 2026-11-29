package payment

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every payment domain event satisfies.
type Event interface{ isPaymentEvent() }

// ActionRecorded names the one event of a payment.
const ActionRecorded = "recorded"

// ChangedEvent fires when a payment is recorded.
type ChangedEvent struct {
	PaymentID   ID
	TenantID    tenant.ID
	SupplierID  string
	AmountPaise int64
	Action      string
	At          time.Time
}

func (ChangedEvent) isPaymentEvent() {}
