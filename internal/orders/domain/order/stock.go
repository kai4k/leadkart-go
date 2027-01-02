package order

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// StockState says what Inventory answered about a confirmed order's stock. Inventory owns the stock: the order only
// records the answer to the reservation request it last made, so it can refuse to pack goods nobody holds.
type StockState string

// The stock states: none (no request made), awaiting (asked, not answered), held (the whole order) and short (not the
// whole order: nothing is held unless the company keeps the available units).
const (
	StockNone     StockState = "none"
	StockAwaiting StockState = "awaiting"
	StockHeld     StockState = "held"
	StockShort    StockState = "short"
)

// Shortfall is one product line Inventory could not reserve in full.
type Shortfall struct {
	ProductID         string
	RequestedQuantity int64
	AvailableQuantity int64
}

// StockGap is a batch that would serve the order once its missing Field is filled.
type StockGap struct {
	BatchID     string
	BatchNumber string
	Field       string
}

var (
	// ErrStockNotHeld is returned when a confirmed order is packed or invoiced while Inventory does not hold its stock.
	ErrStockNotHeld = errors.New("order: the stock is not held")
	// ErrStockNotShort is returned by [Order.RetryReservation] for an order whose stock is not to be asked for again.
	ErrStockNotShort = errors.New("order: the order has no stock to ask for again")
)

// orderStock is the order's side of its reservation: the state, when and by whom it was asked and why it is short.
type orderStock struct {
	state       StockState
	requestedAt *time.Time
	requestedBy memberid.ID
	shortfalls  []Shortfall
	gap         *StockGap
}

// StockState is the recorded answer about the order's stock.
func (o *Order) StockState() StockState { return o.stock.state }

// StockRequestedAt is when the stock was last asked for; nil while nothing was asked.
func (o *Order) StockRequestedAt() *time.Time { return o.stock.requestedAt }

// StockRequestedBy is the member whose action last asked for the stock; "" while nothing was asked.
func (o *Order) StockRequestedBy() memberid.ID { return o.stock.requestedBy }

// StockShortfalls are the lines of a short answer.
func (o *Order) StockShortfalls() []Shortfall { return slices.Clone(o.stock.shortfalls) }

// StockGap is the batch a short answer named, or nil.
func (o *Order) StockGap() *StockGap { return o.stock.gap }

// StockReserved records that Inventory holds the order's stock under requestID. It acts only on the order's current
// request while it waits, so a stale or redelivered answer changes nothing and false is returned.
func (o *Order) StockReserved(requestID string, _ time.Time) bool {
	if !o.awaitsStock(requestID) {
		return false
	}
	o.stock.state = StockHeld
	return true
}

// StockShort records that Inventory could not hold the order's stock under requestID, with the same conditions as
// [Order.StockReserved].
func (o *Order) StockShort(requestID string, shortfalls []Shortfall, gap *StockGap, _ time.Time) bool {
	if !o.awaitsStock(requestID) {
		return false
	}
	o.stock.state, o.stock.shortfalls, o.stock.gap = StockShort, slices.Clone(shortfalls), gap
	return true
}

func (o *Order) awaitsStock(requestID string) bool {
	return o.stock.state == StockAwaiting && requestID != "" && requestID == o.reservationRequestID
}

// RetryReservation asks Inventory again for the whole stock of a confirmed or packed order: a short one under
// newRequestID, typically after goods came in; one whose held stock may no longer be sold (unsellable) also under
// newRequestID, so Inventory releases it and picks other batches; one still awaiting its answer sends the same request
// again (Inventory decides a request once, so nothing is held twice) and restarts the wait. Any other order is
// [ErrStockNotShort].
func (o *Order) RetryReservation(newRequestID string, actor memberid.ID, now time.Time, unsellable bool) error {
	again := o.stock.state == StockShort || o.stock.state == StockAwaiting || (o.stock.state == StockHeld && unsellable)
	if (o.state != StateConfirmed && o.state != StatePacked) || !again {
		return ErrStockNotShort
	}
	if strings.TrimSpace(newRequestID) == "" || actor == "" || now.IsZero() {
		return fmt.Errorf("%w: a request, an actor and a time are required", ErrInvalid)
	}
	o.recordEvent(o.askAgain(newRequestID, actor, now))
	return nil
}

// askAgain asks Inventory for the order's lines once more, under newRequestID unless an ask is still unanswered, and
// returns the ask for the caller to record.
func (o *Order) askAgain(newRequestID string, actor memberid.ID, now time.Time) ReservationRetriedEvent {
	if o.stock.state != StockAwaiting {
		o.reservationRequestID = newRequestID
	}
	o.askStock(actor, now)
	return ReservationRetriedEvent{
		OrderID: o.id, TenantID: o.tenantID, ReservationRequestID: o.reservationRequestID, Items: o.ConfirmedItems(),
		RetriedBy: actor, RetriedAt: now,
	}
}

// askStock starts the wait for Inventory's answer to the reservation request actor made at now.
func (o *Order) askStock(actor memberid.ID, now time.Time) {
	o.stock = orderStock{state: StockAwaiting, requestedAt: &now, requestedBy: actor}
}

// forgetStock drops what was recorded about the stock: the order asks for none.
func (o *Order) forgetStock() {
	o.stock = orderStock{state: StockNone}
}

func stockFromSnapshot(s Snapshot) orderStock {
	st := orderStock{state: s.StockState, requestedAt: s.StockRequestedAt, requestedBy: s.StockRequestedBy,
		shortfalls: slices.Clone(s.StockShortfalls), gap: s.StockGap}
	if st.state == "" {
		st.state = StockNone
	}
	return st
}
