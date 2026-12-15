package advancerefund

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// Event is the sealed marker every advance refund domain event satisfies.
type Event interface{ isAdvanceRefundEvent() }

// One event per fact (ADR 0083): each type names one thing that happened.

// Refunded — a receipt's money on account was paid back to the customer (orders.advance_refunded.v1).
type Refunded struct {
	RefundID       ID
	TenantID       tenant.ID
	CustomerLeadID string
	ReceiptID      receipt.ID
	OrderID        string
	AmountPaise    int64
	Method         payment.Method
	At             time.Time
}

func (Refunded) isAdvanceRefundEvent() {}

// Reversed — a wrong advance refund was undone: its amount is back on the receipt's account
// (orders.advance_refund_reversed.v1).
type Reversed struct {
	RefundID       ID
	ReversalID     ID
	TenantID       tenant.ID
	CustomerLeadID string
	ReceiptID      receipt.ID
	OrderID        string
	AmountPaise    int64
	Reason         string
	At             time.Time
}

func (Reversed) isAdvanceRefundEvent() {}
