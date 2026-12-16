package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// The order's answer in the token saga (a token is a receipt earmarked to its order, ADR 0086; one aggregate per
// transaction, owner 2026-12-15). A receipt recorded for an order is saved pending under the customer's money lock
// (orders.receipt_recorded.v1 names the order); the order takes it as its token in its own transaction, or refuses it,
// and answers with one of these, enqueued in that order transaction. The money side then holds the receipt for the
// order, or releases it with the reason. TenantScoped. In-module: Orders consumes them (the hold and release earmark
// subscribers).

// OrderTokenAcceptedV1 — the order took the receipt as its token (quotation_approved → token_paid), or already holds it
// (a redelivery answers again).
type OrderTokenAcceptedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OrderID       string    `json:"order_id"`
	ReceiptID     string    `json:"receipt_id"`
	AcceptedAtUTC time.Time `json:"accepted_at_utc"`
}

// TopicOrderTokenAcceptedV1 is the canonical wire alias.
const TopicOrderTokenAcceptedV1 = "orders.order_token_accepted.v1"

// Topic returns the canonical wire alias.
func (OrderTokenAcceptedV1) Topic() string { return TopicOrderTokenAcceptedV1 }

// OccurredAt returns the domain timestamp.
func (e OrderTokenAcceptedV1) OccurredAt() time.Time { return e.AcceptedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderTokenAcceptedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// OrderTokenRefusedV1 — the order refused the receipt as its token. Reason is order_cancelled (the order is
// cancelled), token_already_recorded (other money paid its token) or order_not_awaiting_token (the order is past its
// token); the money side releases the receipt with it, and its money is the customer's credit.
type OrderTokenRefusedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OrderID       string    `json:"order_id"`
	ReceiptID     string    `json:"receipt_id"`
	Reason        string    `json:"reason"`
	RefusedAtUTC  time.Time `json:"refused_at_utc"`
}

// TopicOrderTokenRefusedV1 is the canonical wire alias.
const TopicOrderTokenRefusedV1 = "orders.order_token_refused.v1"

// Topic returns the canonical wire alias.
func (OrderTokenRefusedV1) Topic() string { return TopicOrderTokenRefusedV1 }

// OccurredAt returns the domain timestamp.
func (e OrderTokenRefusedV1) OccurredAt() time.Time { return e.RefusedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderTokenRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderTokenAcceptedV1{}
	_              = register(OrderTokenAcceptedV1{})
	_ TenantScoped = OrderTokenRefusedV1{}
	_              = register(OrderTokenRefusedV1{})
)
