package bill

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every bill domain event satisfies.
type Event interface{ isBillEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Posted — a supplier bill was entered.
type Posted struct {
	BillID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Posted) isBillEvent() {}

// VarianceAccepted — the bill's variance against its receipt was accepted.
type VarianceAccepted struct {
	BillID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (VarianceAccepted) isBillEvent() {}

// Paid — a payment was set against the bill.
type Paid struct {
	BillID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Paid) isBillEvent() {}

// Debited — a debit note was set against the bill.
type Debited struct {
	BillID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Debited) isBillEvent() {}

// DebitReversed — the debit of a failed debit note was put back on the bill's outstanding.
type DebitReversed struct {
	BillID      ID
	TenantID    tenant.ID
	SupplierID  string
	NoteID      string
	AmountPaise int64
	At          time.Time
}

func (DebitReversed) isBillEvent() {}

// PaymentReversed — an amount a payment or an opening credit had settled was put back on the bill's outstanding
// (the application was reversed).
type PaymentReversed struct {
	BillID      ID
	TenantID    tenant.ID
	SupplierID  string
	AmountPaise int64
	At          time.Time
}

func (PaymentReversed) isBillEvent() {}
