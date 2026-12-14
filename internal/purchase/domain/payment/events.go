package payment

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every payment domain event satisfies.
type Event interface{ isPaymentEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Recorded — a supplier payment was recorded (AmountPaise is the payment).
type Recorded struct {
	PaymentID   ID
	TenantID    tenant.ID
	SupplierID  string
	AmountPaise int64
	At          time.Time
}

func (Recorded) isPaymentEvent() {}

// Cancelled — a payment entered by mistake was cancelled: it keeps its number, and its money (AmountPaise) no
// longer counts.
type Cancelled struct {
	PaymentID   ID
	TenantID    tenant.ID
	SupplierID  string
	AmountPaise int64
	Reason      string
	At          time.Time
}

func (Cancelled) isPaymentEvent() {}
