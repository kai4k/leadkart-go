package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderTokenMovedV1 signals the money that paid an order's token was returned (a token cheque bounced after it
// cleared) but other live money of the order pays it: the order stays token_paid and its token is now TokenKind /
// TokenID (was PriorTokenKind / PriorTokenID). Kinds are receipt | cheque_payment; the ids name the receipt or the
// payment. One per move. TenantScoped.
type OrderTokenMovedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	OrderID        string    `json:"order_id"`
	PriorTokenKind string    `json:"prior_token_kind"`
	PriorTokenID   string    `json:"prior_token_id"`
	TokenKind      string    `json:"token_kind"`
	TokenID        string    `json:"token_id"`
	ByMembershipID string    `json:"by_membership_id"`
	MovedAtUTC     time.Time `json:"moved_at_utc"`
}

// TopicOrderTokenMovedV1 is the canonical wire alias.
const TopicOrderTokenMovedV1 = "orders.order_token_moved.v1"

// Topic returns the canonical wire alias.
func (OrderTokenMovedV1) Topic() string { return TopicOrderTokenMovedV1 }

// OccurredAt returns the domain timestamp.
func (e OrderTokenMovedV1) OccurredAt() time.Time { return e.MovedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderTokenMovedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderTokenMovedV1{}
	_              = register(OrderTokenMovedV1{})
)
