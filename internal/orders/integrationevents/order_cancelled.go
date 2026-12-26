package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderCancelledV1 signals an Order moved to the terminal `cancelled` state.
// TenantScoped — consumed by the compensation subscribers per ADR 0063 §4:
// PriorState decides which fire (invoiced → Invoice→CreditNote; dispatched →
// Dispatch cancel-consignment; confirmed → Inventory unreserve). Drain-mapped:
// every field is present on the domain CancelledEvent.
//
// Money is the person's choice for the money on the order (keep_as_advance, refund; omitted when none was on it) and
// Refund how a refunded order's money is paid back (omitted unless Money is refund): the cancel's settlement moves the
// money by them. CancelledByOperatorPersonID is LeadKart's operator person when staff cancelled inside the company's
// operator scope (omitted otherwise; CancelledByMembership is then the session's membership).
type OrderCancelledV1 struct {
	OrderID                     string             `json:"order_id"`
	TenantIDClaim               uuid.UUID          `json:"tenant_id"`
	PriorState                  string             `json:"prior_state"`
	Reason                      string             `json:"reason"`
	Money                       string             `json:"money,omitempty"`
	Refund                      *RefundInstruction `json:"refund,omitzero"`
	CancelledAtUTC              time.Time          `json:"cancelled_at_utc"`
	CancelledByMembership       string             `json:"cancelled_by_membership_id"`
	CancelledByOperatorPersonID string             `json:"cancelled_by_operator_person_id,omitzero"`
	// ReservationRequestID is the confirm's reserve (omitted before a confirm): Inventory voids it if it has not run.
	ReservationRequestID string `json:"reservation_request_id,omitzero"`
}

// RefundInstruction is how money is paid back to the customer: the method (a payment method), the bank reference
// (omitted when none) and the day.
type RefundInstruction struct {
	Method     string    `json:"method"`
	Reference  string    `json:"reference,omitempty"`
	RefundedOn time.Time `json:"refunded_on"`
}

// TopicOrderCancelledV1 is the canonical wire alias.
const TopicOrderCancelledV1 = "orders.order_cancelled.v1"

// Topic returns the canonical wire alias.
func (OrderCancelledV1) Topic() string { return TopicOrderCancelledV1 }

// OccurredAt returns the domain timestamp.
func (e OrderCancelledV1) OccurredAt() time.Time { return e.CancelledAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderCancelledV1{}
	_              = register(OrderCancelledV1{})
)
