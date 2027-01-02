package order

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// Delivery is Dispatch's fact: it says when the goods arrived, and can take that back. Its events may arrive
// late or out of order, so each carries its moment and the order keeps the later one (to the microsecond, as
// stored).

// MarkDelivered transitions dispatched → delivered. A delivery already recorded, or one taken back since, is a
// no-op at any state, so redelivery of the event never errors.
func (o *Order) MarkDelivered(actor memberid.ID, deliveredAt time.Time) error {
	at := deliveredAt.Truncate(time.Microsecond)
	if !after(at, o.deliveryCorrectedAt) || !after(at, o.deliveredAt) {
		return nil
	}
	return o.stampDelivered(actor, at)
}

// stampDelivered records the delivery; only the first one advances the order.
func (o *Order) stampDelivered(actor memberid.ID, at time.Time) error {
	if o.deliveredAt == nil {
		if err := o.advance(StateDelivered, actor, at); err != nil {
			return err
		}
	}
	o.deliveredAt = &at
	return nil
}

// UndoDelivery takes back a delivery recorded before correctedAt: a delivered or complete order is dispatched
// again. It reports whether anything changed. No event: nothing is dispatched again.
func (o *Order) UndoDelivery(correctedAt time.Time) bool {
	at := correctedAt.Truncate(time.Microsecond)
	if !after(at, o.deliveryCorrectedAt) {
		return false
	}
	o.deliveryCorrectedAt = &at
	if o.deliveredAt != nil && o.deliveredAt.Before(at) {
		o.state, o.deliveredAt, o.completedAt = StateDispatched, nil, nil
	}
	return true
}

// after reports whether at is later than mark; anything is later than no mark.
func after(at time.Time, mark *time.Time) bool { return mark == nil || at.After(*mark) }
