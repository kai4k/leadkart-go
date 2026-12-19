package order

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// ErrAdvanceNotMet is a confirm of an order whose advance is not paid and not waived. Map to HTTP 409
// advance_not_met; [AdvanceNotMetError] carries the amounts.
var ErrAdvanceNotMet = errors.New("order: the advance due is not paid")

// AdvanceNotMetError is [ErrAdvanceNotMet] with what was due and what was paid.
type AdvanceNotMetError struct{ RequiredPaise, PaidPaise int64 }

func (e *AdvanceNotMetError) Error() string {
	return fmt.Sprintf("%v: %d of %d paise", ErrAdvanceNotMet, e.PaidPaise, e.RequiredPaise)
}

// Unwrap makes errors.Is match [ErrAdvanceNotMet].
func (e *AdvanceNotMetError) Unwrap() error { return ErrAdvanceNotMet }

// ConfirmInput is one confirm. AdvanceRequiredPaise is the advance the company's rule asks of this order and
// AdvancePaidPaise the live money on its token, both measured by the confirming command. Waive confirms past a short
// advance and needs the override recorded first ([Order.RecordCreditOverride]).
type ConfirmInput struct {
	Actor                membership.ID
	Now                  time.Time
	ReservationRequestID string
	AdvanceRequiredPaise int64
	AdvancePaidPaise     int64
	Waive                bool
}

// AdvanceRequiredPaise is the advance that was due when the order was confirmed, nil before a confirm.
func (o *Order) AdvanceRequiredPaise() *int64 { return o.advanceRequiredPaise }

// AdvanceWaived reports whether the order was confirmed with a short advance, under an override.
func (o *Order) AdvanceWaived() bool { return o.advanceWaived }

// judgeAdvance decides whether the advance lets a confirm from the order's state go ahead, and whether it goes by a
// waiver. A token_paid order needs the advance paid; a quotation_approved one has no token, so it needs none due. A
// waiver of nothing short is ignored: a token that met the advance meanwhile must not fail the confirm.
func judgeAdvance(from State, overrideReason string, in ConfirmInput) (waived bool, err error) {
	var short bool
	switch from {
	case StateQuotationApproved:
		short = in.AdvanceRequiredPaise > 0
	case StateTokenPaid:
		short = in.AdvancePaidPaise < in.AdvanceRequiredPaise
	default:
		return false, fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, from, StateConfirmed)
	}
	switch {
	case !short:
		return false, nil
	case !in.Waive:
		return false, &AdvanceNotMetError{RequiredPaise: in.AdvanceRequiredPaise, PaidPaise: in.AdvancePaidPaise}
	case overrideReason == "":
		return false, fmt.Errorf("%w: a waived advance needs a recorded override", ErrInvalid)
	}
	return true, nil
}
