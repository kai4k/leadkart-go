package receipt

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// Event is the sealed marker every receipt domain event satisfies.
type Event interface{ isReceiptEvent() }

// One event per fact (ADR 0083): each type names one thing that happened. Using or restoring credit and moving
// money out as an advance refund are facts of the credit application or the advance refund written in the same
// transaction; the receipt records no second event for them.

// Recorded — a customer receipt was recorded (Number is its RCT number; OnAccountPaise is what no application took at
// entry; OrderID is set for a token receipt pending for an order, FromOrderID for a transfer from a cancelled order; By
// is who recorded it, the author pair: the member, or the operator person with no membership).
type Recorded struct {
	ReceiptID      ID
	TenantID       tenancy.ID
	Number         string
	CustomerLeadID string
	AmountPaise    int64
	OnAccountPaise int64
	OrderID        string
	FromOrderID    string
	By             creditapplication.Author
	// Actor is the membership the order's token steps move with (an operator's session membership included); never the
	// author. Empty for a receipt that is not for an order.
	Actor memberid.ID
	At    time.Time
	// ReceivedOn is the calendar date the money was received.
	ReceivedOn time.Time
}

func (Recorded) isReceiptEvent() {}

// TokenHeld — the order accepted the receipt as its token: it is held for the order.
type TokenHeld struct {
	ReceiptID ID
	TenantID  tenancy.ID
	OrderID   string
	At        time.Time
}

func (TokenHeld) isReceiptEvent() {}

// TokenApplicationRetried — someone tried again on a held token whose order's invoice has not applied it: the stall clock restarted at At.
type TokenApplicationRetried struct {
	ReceiptID ID
	TenantID  tenancy.ID
	OrderID   string
	At        time.Time
}

func (TokenApplicationRetried) isReceiptEvent() {}

// TokenReleased — the receipt let go of its order, with the reason; its money is the customer's credit.
type TokenReleased struct {
	ReceiptID ID
	TenantID  tenancy.ID
	OrderID   string
	Reason    ReleaseReason
	At        time.Time
}

func (TokenReleased) isReceiptEvent() {}

// TokenApplied — the held receipt was set against the order's invoice (AppliedPaise of it; the rest stays on
// account).
type TokenApplied struct {
	ReceiptID    ID
	TenantID     tenancy.ID
	OrderID      string
	AppliedPaise int64
	At           time.Time
}

func (TokenApplied) isReceiptEvent() {}

// Cancelled — a receipt entered by mistake was cancelled: it keeps its number, and its money no longer counts. OrderID
// is the order it was earmarked to, or ""; By is who cancelled it (the author pair), Actor the membership the order's
// step moves the order with (an operator's session membership included, F8), and ForOrder the person's word to the
// order (their choice, and for cancel_order the money choice, the refund instruction and the money they were shown).
type Cancelled struct {
	ReceiptID      ID
	TenantID       tenancy.ID
	CustomerLeadID string
	OrderID        string
	AmountPaise    int64
	Reason         string
	By             creditapplication.Author
	Actor          memberid.ID
	ForOrder       ForOrder
	At             time.Time
}

func (Cancelled) isReceiptEvent() {}
