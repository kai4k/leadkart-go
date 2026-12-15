package receipt

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every receipt domain event satisfies.
type Event interface{ isReceiptEvent() }

// One event per fact (ADR 0083): each type names one thing that happened. Using or restoring credit and moving
// money out as an advance refund are facts of the credit application or the advance refund written in the same
// transaction; the receipt records no second event for them.

// Recorded — a customer receipt was recorded (OnAccountPaise is what no application took at entry; OrderID is
// set for a token receipt pending for an order, FromOrderID for a transfer from a cancelled order).
type Recorded struct {
	ReceiptID      ID
	TenantID       tenant.ID
	CustomerLeadID string
	AmountPaise    int64
	OnAccountPaise int64
	OrderID        string
	FromOrderID    string
	At             time.Time
}

func (Recorded) isReceiptEvent() {}

// TokenHeld — the order accepted the receipt as its token: it is held for the order.
type TokenHeld struct {
	ReceiptID ID
	TenantID  tenant.ID
	OrderID   string
	At        time.Time
}

func (TokenHeld) isReceiptEvent() {}

// TokenReleased — the receipt let go of its order, with the reason; its money is the customer's credit.
type TokenReleased struct {
	ReceiptID ID
	TenantID  tenant.ID
	OrderID   string
	Reason    ReleaseReason
	At        time.Time
}

func (TokenReleased) isReceiptEvent() {}

// TokenApplied — the held receipt was set against the order's invoice (AppliedPaise of it; the rest stays on
// account).
type TokenApplied struct {
	ReceiptID    ID
	TenantID     tenant.ID
	OrderID      string
	AppliedPaise int64
	At           time.Time
}

func (TokenApplied) isReceiptEvent() {}

// Cancelled — a receipt entered by mistake was cancelled: it keeps its number, and its money no longer counts.
type Cancelled struct {
	ReceiptID      ID
	TenantID       tenant.ID
	CustomerLeadID string
	AmountPaise    int64
	Reason         string
	At             time.Time
}

func (Cancelled) isReceiptEvent() {}
