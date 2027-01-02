package bill

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Event is the sealed marker every bill domain event satisfies.
type Event interface{ isBillEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Posted — a supplier bill was entered.
type Posted struct {
	BillID     ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (Posted) isBillEvent() {}

// Revised — a held bill was entered again.
type Revised struct {
	BillID     ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (Revised) isBillEvent() {}

// VarianceAccepted — the bill's variance against its receipt was accepted.
type VarianceAccepted struct {
	BillID     ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (VarianceAccepted) isBillEvent() {}

// Paid — a payment was set against the bill.
type Paid struct {
	BillID     ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (Paid) isBillEvent() {}

// Debited — a debit note was set against the bill.
type Debited struct {
	BillID     ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (Debited) isBillEvent() {}

// DebitReversed — a debit put back on the bill (failed note or undone application): a debit note's amount went
// back onto the outstanding, because the note failed or because the application of its credit was reversed.
type DebitReversed struct {
	BillID      ID
	TenantID    tenancy.ID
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
	TenantID    tenancy.ID
	SupplierID  string
	AmountPaise int64
	At          time.Time
}

func (PaymentReversed) isBillEvent() {}

// Cancelled — the bill was cancelled; each receipt it billed takes its quantities back.
type Cancelled struct {
	BillID     ID
	TenantID   tenancy.ID
	SupplierID string
	NumberSeq  int64
	InvoiceNo  string
	Reason     string
	By         memberid.ID
	At         time.Time
	Receipts   []ReceiptRelease
}

func (Cancelled) isBillEvent() {}
