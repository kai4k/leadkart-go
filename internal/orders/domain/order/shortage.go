package order

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// What a person may do with a confirmed order whose stock is short, besides waiting for it: refuse it, ship what is
// there and keep the rest as a backorder, or reduce the order to what is there (the company's
// fulfilment.shortage_allowed says which).

// ReopenReasonShortStock is why an order goes back to quotation: it was refused because its stock is short.
const ReopenReasonShortStock = "short_stock_refused"

// MaxReductionReasonChars mirrors the CHECK on orders.orders.reduction_reason.
const MaxReductionReasonChars = 300

// ErrNothingAvailable is returned when a short order has no unit to ship, so there is nothing to cut it to.
var ErrNothingAvailable = errors.New("order: no unit of the order is available")

// ErrShortageChoiceNotAllowed is returned for a shortage choice the company's policy does not allow.
var ErrShortageChoiceNotAllowed = errors.New("order: the company does not allow this choice for a short order")

// CutInput is who cuts a short order down to its available units, when, the reservation request the order asks again
// with and the GST rule its new totals are worked out by.
type CutInput struct {
	Actor                memberid.ID
	Now                  time.Time
	ReservationRequestID string
	TaxRule              quotation.TaxRule
}

// orderCut is what cutting a short order leaves behind: where a backorder came from, and who reduced an order and why.
type orderCut struct {
	backorderOf     ID
	reducedBy       memberid.ID
	reductionReason string
	reducedAt       *time.Time
}

// BackorderOf is the order this one holds the unshipped units of, "" for an order that is no backorder.
func (o *Order) BackorderOf() ID { return o.cut.backorderOf }

// Reduction is who cut the order to its available units, why and when; the reason is empty when nobody did.
func (o *Order) Reduction() (by memberid.ID, reason string, at *time.Time) {
	return o.cut.reducedBy, o.cut.reductionReason, o.cut.reducedAt
}

// ShipAvailable cuts a short confirmed order to the units Inventory has, asks for them, and returns the backorder that
// holds the rest. The backorder is confirmed and short: Try again asks for its stock once goods are in. It records no
// event, because the order's confirm already booked the whole sale.
func (o *Order) ShipAvailable(childID ID, childNumberSeq int64, in CutInput) (*Order, error) {
	if childID.IsZero() || childNumberSeq <= 0 {
		return nil, fmt.Errorf("%w: a backorder needs an id and a number", ErrInvalid)
	}
	kept, rest, err := cutToAvailable(o, in)
	if err != nil {
		return nil, err
	}
	restTotals, err := quotation.ComputeTotals(rest, o.taxBasis, in.TaxRule)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	now, noAdvance := in.Now, int64(0)
	child := &Order{
		id: childID, tenantID: o.tenantID, approvedQuotationID: o.approvedQuotationID, customerLeadID: o.customerLeadID,
		state: StateConfirmed, confirmedItems: rest, taxBasis: o.taxBasis, totals: restTotals,
		confirmedAt: &now, createdAt: now, createdByMembershipID: in.Actor, sellerMembershipID: o.sellerMembershipID,
		numberSeq: childNumberSeq, creditTermsDays: o.creditTermsDays,
		creditOverrideBy: o.creditOverrideBy, creditOverrideReason: o.creditOverrideReason, creditOverrideAt: o.creditOverrideAt,
		advanceRequiredPaise: &noAdvance, cut: orderCut{backorderOf: o.id},
	}
	child.stock = orderStock{state: StockShort, requestedAt: &now, requestedBy: in.Actor}
	for _, p := range child.ConfirmedPerProduct() {
		child.stock.shortfalls = append(child.stock.shortfalls, Shortfall{ProductID: p.ProductID, RequestedQuantity: p.Quantity})
	}
	asked, err := o.askForCut(kept, in)
	if err != nil {
		return nil, err
	}
	o.recordEvent(asked)
	return child, nil
}

// ReduceToAvailable cuts a short confirmed order to the units Inventory has and drops the rest, recording who did and
// why, and asks for what is left.
func (o *Order) ReduceToAvailable(reason string, in CutInput) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > MaxReductionReasonChars {
		return fmt.Errorf("%w: a reduction needs a reason of 1 to %d characters", ErrInvalid, MaxReductionReasonChars)
	}
	kept, _, err := cutToAvailable(o, in)
	if err != nil {
		return err
	}
	asked, err := o.askForCut(kept, in)
	if err != nil {
		return err
	}
	o.recordEvent(asked)
	now := in.Now
	o.cut.reducedBy, o.cut.reductionReason, o.cut.reducedAt = in.Actor, reason, &now
	return nil
}

// cutToAvailable splits the lines of a short confirmed order into the units that ship and the rest. A product Inventory
// did not name ships in full. A line that ships in part keeps paid units first, rounded up, and at least one of them
// stays on each side.
func cutToAvailable(o *Order, in CutInput) (kept, rest []quotation.LineItem, err error) {
	if o.state != StateConfirmed || o.stock.state != StockShort {
		return nil, nil, ErrStockNotShort
	}
	if err := requireActorAndTime(in.Actor, in.Now); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(in.ReservationRequestID) == "" || in.TaxRule == nil {
		return nil, nil, fmt.Errorf("%w: a reservation request and a tax rule are required", ErrInvalid)
	}
	left := map[string]int64{}
	for _, s := range o.stock.shortfalls {
		left[s.ProductID] = s.AvailableQuantity
	}
	for _, line := range o.confirmedItems {
		units := line.Units()
		ship := units
		if available, short := left[line.ProductID]; short {
			ship = min(units, available)
		}
		paid := int64(0)
		if ship > 0 {
			paid = (ship*int64(line.Quantity) + units - 1) / units
			if ship < units {
				paid = min(paid, int64(line.Quantity)-1)
			}
		}
		if paid == 0 {
			rest = append(rest, line)
			continue
		}
		if _, short := left[line.ProductID]; short {
			left[line.ProductID] -= ship
		}
		here := line
		here.Quantity, here.FreeQuantity = int32(paid), int32(ship-paid) //nolint:gosec // G115: ship-paid is at most the line's free quantity
		kept = append(kept, here)
		if ship < units {
			there := line
			there.Quantity, there.FreeQuantity = line.Quantity-here.Quantity, line.FreeQuantity-here.FreeQuantity
			rest = append(rest, there)
		}
	}
	if len(kept) == 0 {
		return nil, nil, ErrNothingAvailable
	}
	if len(rest) == 0 {
		return nil, nil, ErrStockNotShort
	}
	return kept, rest, nil
}

// askForCut gives the order its cut lines and their totals and asks Inventory for them under the new request; the
// caller records the ask it returns.
func (o *Order) askForCut(kept []quotation.LineItem, in CutInput) (ReservationRetriedEvent, error) {
	totals, err := quotation.ComputeTotals(kept, o.taxBasis, in.TaxRule)
	if err != nil {
		return ReservationRetriedEvent{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	o.confirmedItems, o.totals = slices.Clone(kept), totals
	return o.askAgain(in.ReservationRequestID, in.Actor, in.Now), nil
}

// RefuseShort takes a short confirmed order back because its stock is not there: to token_paid when money paid its
// token, else to quotation_approved, asking Inventory to release anything held under releaseRequestID. A backorder is
// not refused (its sale was booked on the first order); it is cancelled.
func (o *Order) RefuseShort(releaseRequestID string, actor memberid.ID, now time.Time) error {
	if o.state != StateConfirmed || o.stock.state != StockShort {
		return ErrStockNotShort
	}
	if !o.cut.backorderOf.IsZero() {
		return fmt.Errorf("%w: cancel a backorder instead of refusing it", ErrInvalidTransition)
	}
	to := StateQuotationApproved
	if !o.tokenRef.IsZero() {
		to = StateTokenPaid
	}
	reopened, err := takeBack(o, to, releaseRequestID, ReopenReasonShortStock, actor, now)
	if err != nil {
		return err
	}
	o.recordEvent(reopened)
	return nil
}

// reopenReason is what a release's ask said; one stored with none was a withdrawn token.
func (a StockReleaseAsk) reopenReason() string { return cmp.Or(a.Reason, ReopenReasonTokenWithdrawn) }
