package ordertest

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// Held records Inventory's "held" answer to the confirmed order's request: a confirmed order is packed only once its
// stock is held.
func Held(o *order.Order, at time.Time) { o.StockReserved(o.ReservationRequestID(), at) }

// Pack is [order.Order.MarkPacked] after the held answer.
func Pack(o *order.Order, actor membership.ID, at time.Time) error {
	Held(o, at)
	return o.MarkPacked(actor, at)
}
