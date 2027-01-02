package goodsreceipt

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	TenantID   tenancy.ID
	NumberSeq  int64
	SupplierID string
	Lines      []RecordedLine
	RecordedBy memberid.ID
	At         time.Time
}

func (Recorded) isGoodsReceiptEvent() {}

// Received — a goods receipt was received: at once when no product line takes units in, else when
// Inventory took them in.
type Received struct {
	ReceiptID  ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (Received) isGoodsReceiptEvent() {}

// Failed — a pending goods receipt failed: Inventory refused and nothing came in.
type Failed struct {
	ReceiptID   ID
	TenantID    tenancy.ID
	NumberSeq   int64
	Failure     Failure
	RequestedBy memberid.ID
	At          time.Time
}

func (Failed) isGoodsReceiptEvent() {}

// Billed — a bill took part of a receipt.
type Billed struct {
	ReceiptID  ID
	TenantID   tenancy.ID
	SupplierID string
	At         time.Time
}

func (Billed) isGoodsReceiptEvent() {}

// CancelStarted — a cancellation waits for the packing material to leave. Also that step sent again.
type CancelStarted struct {
	ReceiptID   ID
	TenantID    tenancy.ID
	NumberSeq   int64
	AttemptID   string
	Materials   []MaterialQty
	RequestedBy memberid.ID
	At          time.Time
}

func (CancelStarted) isGoodsReceiptEvent() {}

// CancelRequested — Inventory is asked to take the receipt's units back out of its batches. Also that step
// sent again.
type CancelRequested struct {
	ReceiptID   ID
	TenantID    tenancy.ID
	NumberSeq   int64
	AttemptID   string
	Batches     []ReversedBatch
	RequestedBy memberid.ID
	At          time.Time
}

func (CancelRequested) isGoodsReceiptEvent() {}

// Cancelled — a goods receipt was cancelled.
type Cancelled struct {
	ReceiptID       ID
	TenantID        tenancy.ID
	NumberSeq       int64
	PurchaseOrderID string
	Reason          string
	OrderLines      []OrderLineQty
	CancelledBy     memberid.ID
	At              time.Time
}

func (Cancelled) isGoodsReceiptEvent() {}

// CancelFailed — a cancellation was refused and the receipt is received again. RestoreMaterials says the
// packing material had already left and must come back.
type CancelFailed struct {
	ReceiptID        ID
	TenantID         tenancy.ID
	NumberSeq        int64
	AttemptID        string
	Code             string
	BatchID          string
	BatchNumber      string
	ShortQty         int64
	RestoreMaterials bool
	Materials        []MaterialQty
	At               time.Time
}

func (CancelFailed) isGoodsReceiptEvent() {}

// BillingReversed — the receipt took back what a cancelled bill had billed of it.
type BillingReversed struct {
	ReceiptID  ID
	TenantID   tenancy.ID
	SupplierID string
	BillID     string
	At         time.Time
}

func (BillingReversed) isGoodsReceiptEvent() {}

// Abandoned — a member gave up waiting: Inventory is asked to refuse the request it has not answered. RequestID
// is the receipt's id, or the attempt's when Cancel.
type Abandoned struct {
	ReceiptID   ID
	TenantID    tenancy.ID
	RequestID   string
	Cancel      bool
	RequestedBy memberid.ID
	At          time.Time
}

func (Abandoned) isGoodsReceiptEvent() {}
