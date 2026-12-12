package goodsreceipt

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every goodsreceipt domain event satisfies.
type Event interface{ isGoodsReceiptEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// RecordedLine is one product line of a recorded receipt as Inventory takes it in: the batch it names, the
// maker printed on it and what the units cost. Quantity is accepted plus free units, never the rejected.
type RecordedLine struct {
	LineNo                     int
	ItemID                     string
	BatchNumber                string
	MfgDate                    time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	LandedRatePaise            int64
	Quantity                   int64
}

// Recorded — a goods receipt was recorded Pending: Inventory is asked to take its product lines in. It is
// also the request sent again by a resend.
type Recorded struct {
	ReceiptID  ID
	TenantID   tenant.ID
	NumberSeq  int64
	SupplierID string
	Lines      []RecordedLine
	RecordedBy membership.ID
	At         time.Time
}

func (Recorded) isGoodsReceiptEvent() {}

// Received — a goods receipt was received: at once when no product line takes units in, else when
// Inventory took them in.
type Received struct {
	ReceiptID  ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Received) isGoodsReceiptEvent() {}

// Failed — a pending goods receipt failed: Inventory refused and nothing came in.
type Failed struct {
	ReceiptID   ID
	TenantID    tenant.ID
	NumberSeq   int64
	Failure     Failure
	RequestedBy membership.ID
	At          time.Time
}

func (Failed) isGoodsReceiptEvent() {}

// Billed — a bill took part of a receipt.
type Billed struct {
	ReceiptID  ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Billed) isGoodsReceiptEvent() {}
