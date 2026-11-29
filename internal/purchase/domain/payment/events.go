package payment

import (
	"context"
	"errors"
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

// ErrNotFound — no payment for the (tenant, id) pair (404).
var ErrNotFound = errors.New("payment: not found")

// Repository persists [Payment] aggregates. Append-only: a payment is written once, and a mistake is
// corrected by a new document, never by an edit (no UpdateByID, like the Orders payment receipt).
type Repository interface {
	// Add persists a new payment and drains its events.
	Add(ctx context.Context, p *Payment) error

	// GetByID returns the payment or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Payment, error)
}
