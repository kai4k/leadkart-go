package order

import (
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ReopenReasonAmended is why a confirmed order goes back to quotation: its lines were changed, so it is confirmed again.
const ReopenReasonAmended = "order_amended"

// AmendInput is the lines an order now holds, who changed them and when, the stock release a confirmed order asks for
// and the GST rule its new totals are worked out by.
type AmendInput struct {
	Items            []quotation.LineItem
	Actor            memberid.ID
	Now              time.Time
	ReleaseRequestID string
	TaxRule          quotation.TaxRule
}

// Amend changes the lines of an order that is not packed yet. A confirmed order goes back as a short order refused does
// (token_paid when money paid its token, else quotation_approved): Inventory releases its stock, and confirming it again
// runs the confirm's checks on the new amount and reserves the new lines. A backorder is not amended (its sale was booked
// on the first order); it is cancelled.
func (o *Order) Amend(in AmendInput) error {
	switch o.state {
	case StateQuotationApproved, StateTokenPaid, StateConfirmed:
	default:
		return fmt.Errorf("%w: an order is amended before it is packed", ErrInvalidTransition)
	}
	if !o.cut.backorderOf.IsZero() {
		return fmt.Errorf("%w: cancel a backorder instead of amending it", ErrInvalidTransition)
	}
	if err := requireActorAndTime(in.Actor, in.Now); err != nil {
		return err
	}
	if err := validateLines(in.Items); err != nil {
		return err
	}
	totals, err := quotation.ComputeTotals(in.Items, o.taxBasis, in.TaxRule)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if o.state == StateConfirmed {
		to := StateQuotationApproved
		if !o.tokenRef.IsZero() {
			to = StateTokenPaid
		}
		reopened, err := takeBack(o, to, in.ReleaseRequestID, ReopenReasonAmended, in.Actor, in.Now)
		if err != nil {
			return err
		}
		o.recordEvent(reopened)
	}
	o.confirmedItems, o.totals = slices.Clone(in.Items), totals
	return nil
}

// validateLines is what every set of order lines must pass.
func validateLines(items []quotation.LineItem) error {
	if len(items) == 0 {
		return fmt.Errorf("%w: confirmed_items must be non-empty", ErrInvalid)
	}
	for i := range items {
		if err := items[i].Validate(); err != nil {
			return fmt.Errorf("%w: item[%d]: %w", ErrInvalid, i, err)
		}
	}
	return nil
}
