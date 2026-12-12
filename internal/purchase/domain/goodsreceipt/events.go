package goodsreceipt

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every goodsreceipt domain event satisfies.
type Event interface{ isGoodsReceiptEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Posted — a goods receipt was posted.
type Posted struct {
	ReceiptID  ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Posted) isGoodsReceiptEvent() {}

// Billed — a bill took part of a receipt.
type Billed struct {
	ReceiptID  ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Billed) isGoodsReceiptEvent() {}
