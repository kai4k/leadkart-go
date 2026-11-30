package payment

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every payment domain event satisfies.
type Event interface{ isPaymentEvent() }

// The actions a [ChangedEvent] names: the payment was recorded, or money held on account was set
// against bills (AmountPaise is then the amount applied).
const (
	ActionRecorded       = "recorded"
	ActionAdvanceApplied = "advance_applied"
)

// ChangedEvent fires when a payment is recorded or its advance is applied.
type ChangedEvent struct {
	PaymentID   ID
	TenantID    tenant.ID
	SupplierID  string
	AmountPaise int64
	Action      string
	At          time.Time
}

func (ChangedEvent) isPaymentEvent() {}
