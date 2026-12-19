package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderStockReservationRetriedV1 asks Inventory again for the stock of a confirmed order it answered short (W1 sales
// rules): the whole order, under a new reservation request. Inventory decides each request once, so a redelivery
// reserves nothing again.
type OrderStockReservationRetriedV1 struct {
	TenantIDClaim         uuid.UUID       `json:"tenant_id"`
	OrderID               string          `json:"order_id"`
	ReservationRequestID  string          `json:"reservation_request_id"`
	Items                 []OrderLineItem `json:"items"`
	RetriedByMembershipID string          `json:"retried_by_membership_id"`
	RetriedAtUTC          time.Time       `json:"retried_at_utc"`
}

// TopicOrderStockReservationRetriedV1 is the canonical wire alias.
const TopicOrderStockReservationRetriedV1 = "orders.order_stock_reservation_retried.v1"

// Topic returns the canonical wire alias.
func (OrderStockReservationRetriedV1) Topic() string { return TopicOrderStockReservationRetriedV1 }

// OccurredAt returns the domain timestamp.
func (e OrderStockReservationRetriedV1) OccurredAt() time.Time { return e.RetriedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderStockReservationRetriedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderStockReservationRetriedV1{}
	_              = register(OrderStockReservationRetriedV1{})
)
