package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderReopenedV1 signals a confirmed or packed order went back to quotation_approved (the money that paid its token was
// taken away): the order's stock is to be released and its consignment note withdrawn. Inventory releases what the order
// still holds once per ReleaseRequestID and answers inventory.order_stock_released.v1; in the same transaction it decides
// ReservationRequestID (the confirm's reserve) as refused when that has not run yet, so a late reserve moves nothing.
// Dispatch, for PriorState packed, withdraws a note made by a pack before ReopenedAtUTC. ReservationRequestID is empty for
// an order confirmed without one. One per reopen. TenantScoped.
type OrderReopenedV1 struct {
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	OrderID              string    `json:"order_id"`
	ReservationRequestID string    `json:"reservation_request_id"`
	ReleaseRequestID     string    `json:"release_request_id"`
	PriorState           string    `json:"prior_state"`
	Reason               string    `json:"reason"`
	ByMembershipID       string    `json:"by_membership_id"`
	ReopenedAtUTC        time.Time `json:"reopened_at_utc"`
}

// TopicOrderReopenedV1 is the canonical wire alias.
const TopicOrderReopenedV1 = "orders.order_reopened.v1"

// Topic returns the canonical wire alias.
func (OrderReopenedV1) Topic() string { return TopicOrderReopenedV1 }

// OccurredAt returns the domain timestamp.
func (e OrderReopenedV1) OccurredAt() time.Time { return e.ReopenedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderReopenedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderReopenedV1{}
	_              = register(OrderReopenedV1{})
)
