package purchaseorder

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every purchaseorder domain event satisfies.
type Event interface{ isPurchaseOrderEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Drafted — a purchase order was drafted.
type Drafted struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Drafted) isPurchaseOrderEvent() {}

// Edited — a draft purchase order was edited.
type Edited struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Edited) isPurchaseOrderEvent() {}

// Placed — a purchase order was sent to the supplier.
type Placed struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Placed) isPurchaseOrderEvent() {}

// Received — goods were received against a purchase order (in part or in full).
type Received struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Received) isPurchaseOrderEvent() {}

// ShortClosed — a purchase order was closed with part of it not received.
type ShortClosed struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (ShortClosed) isPurchaseOrderEvent() {}

// Cancelled — a purchase order was cancelled.
type Cancelled struct {
	OrderID    ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Cancelled) isPurchaseOrderEvent() {}

// ReceiptReversed — the quantities of a failed goods receipt were taken off the order again.
type ReceiptReversed struct {
	OrderID    ID
	ReceiptID  string
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (ReceiptReversed) isPurchaseOrderEvent() {}
