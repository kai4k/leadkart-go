package order

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Event is the sealed marker every domain event satisfies.
type Event interface{ isOrderEvent() }

// CreatedEvent fires on ctor — an Order starts in quotation_approved when its
// source Quotation is approved.
type CreatedEvent struct {
	OrderID               ID
	TenantID              tenant.ID
	ApprovedQuotationID   quotation.ID
	CustomerLeadID        quotation.CustomerLeadID
	GrandTotalPaise       int64
	CreatedAt             time.Time
	CreatedByMembershipID membership.ID
}

func (CreatedEvent) isOrderEvent() {}

// AdvancedEvent fires on every state transition: the forward edges, and the dispatch saga's compensation
// (dispatching → invoiced). PriorState + NewState carry
// the diff so subscribers can route on either side.
//
// Per ADR 0063 subscribers route on NewState — Inventory stock-reservation
// filters NewState=confirmed; Notifications "order shipped" filters
// NewState=dispatched.
type AdvancedEvent struct {
	OrderID                  ID
	TenantID                 tenant.ID
	PriorState               State
	NewState                 State
	TransitionedAt           time.Time
	TransitionedByMembership membership.ID
}

func (AdvancedEvent) isOrderEvent() {}

// CancelledEvent fires when Cancel moves the order to the terminal cancelled
// state. PriorState (the state at cancel-time) drives compensation: invoiced
// fires the Invoice → CreditNote subscriber; dispatched also fires the
// Dispatch → cancel-consignment subscriber.
//
// Money is the person's choice for the money on the order ("" when none was on it) and Refund how a refunded order's
// money is paid back (nil unless Money is refund): the settlement moves the money by them. CancelledByOperatorPersonID
// is LeadKart's operator person when staff cancelled inside the company's operator scope, else "".
type CancelledEvent struct {
	OrderID                     ID
	TenantID                    tenant.ID
	PriorState                  State
	Reason                      string
	Money                       MoneyChoice
	Refund                      *RefundInstruction
	CancelledAt                 time.Time
	CancelledByMembership       membership.ID
	CancelledByOperatorPersonID string
}

func (CancelledEvent) isOrderEvent() {}

// ReopenedEvent fires when a confirmed or packed order goes back to quotation_approved ([Order.ReturnToQuotation]): it
// asks Inventory to release the order's stock under ReleaseRequestID, and to void ReservationRequestID (the confirm's
// reserve) if that has not run yet. PriorState says whether a consignment note may exist (packed).
type ReopenedEvent struct {
	OrderID              ID
	TenantID             tenant.ID
	PriorState           State
	ReservationRequestID string
	ReleaseRequestID     string
	Reason               string
	ReopenedAt           time.Time
	ReopenedByMembership membership.ID
}

func (ReopenedEvent) isOrderEvent() {}

// ReservationRetriedEvent fires when a short order asks Inventory for its whole stock again
// ([Order.RetryReservation]).
type ReservationRetriedEvent struct {
	OrderID              ID
	TenantID             tenant.ID
	ReservationRequestID string
	Items                []quotation.LineItem
	RetriedBy            membership.ID
	RetriedAt            time.Time
}

func (ReservationRetriedEvent) isOrderEvent() {}

// TokenMovedEvent fires when the money that paid the order's token was returned but other live money of the order pays
// it: the order stays token_paid and its token ref moves from Prior to Token.
type TokenMovedEvent struct {
	OrderID           ID
	TenantID          tenant.ID
	Prior             TokenRef
	Token             TokenRef
	MovedAt           time.Time
	MovedByMembership membership.ID
}

func (TokenMovedEvent) isOrderEvent() {}
