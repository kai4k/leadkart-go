package payment

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// Limits on why a payment is reversed, in characters.
const (
	MinReversalReasonChars = 10
	MaxReversalReasonChars = 1000
)

var (
	// ErrNotReversible is returned for a payment that is itself a correction or a transfer. Map to HTTP 409.
	ErrNotReversible = errors.New("payment: this payment cannot be reversed")
	// ErrAlreadyReversed is returned for a payment another row already reverses. Map to HTTP 409.
	ErrAlreadyReversed = errors.New("payment: already reversed")
)

// ReversalInput is what [NewReversal] needs beside the payment it undoes.
type ReversalInput struct {
	ID     ID
	Reason string
	By     memberid.ID
	At     time.Time
}

// NewReversal builds the row that undoes a payment recorded by mistake, naming it: a refund is undone by a
// [KindRefundReversal], a cheque's cleared line by a [KindChequeReturn]. The original row stays as it is.
func NewReversal(original *Payment, in ReversalInput) (*Payment, error) {
	var kind Kind
	switch original.Kind() {
	case KindRefund:
		kind = KindRefundReversal
	case KindFull:
		kind = KindChequeReturn
	default:
		return nil, fmt.Errorf("%w: kind %q", ErrNotReversible, original.Kind())
	}
	reason := strings.TrimSpace(in.Reason)
	if n := utf8.RuneCountInString(reason); n < MinReversalReasonChars || n > MaxReversalReasonChars {
		return nil, fmt.Errorf("%w: a reason of %d to %d characters is required", ErrInvalid, MinReversalReasonChars, MaxReversalReasonChars)
	}
	p, err := build(NewInput{
		ID:                   in.ID,
		TenantID:             original.TenantID(),
		OrderID:              original.OrderID(),
		Kind:                 kind,
		Method:               original.Method(),
		AmountPaise:          original.AmountPaise(),
		Notes:                reason,
		ReceivedAt:           in.At,
		RecordedAt:           in.At,
		RecordedByMembership: in.By,
		ChequeID:             original.ChequeID(),
		ChequePresentation:   original.ChequePresentation(),
	})
	if err != nil {
		return nil, err
	}
	p.reversesPaymentID = original.ID()
	return p, nil
}

// ReversesPaymentID is the payment this row reverses, or empty.
func (p *Payment) ReversesPaymentID() ID { return p.reversesPaymentID }

// ChequeLineTakenBack reports whether a row of paid took back the cleared cheque payment id: the reversal naming it, or
// the cheque_return a bank memo wrote for its cheque and presentation, which names no payment.
func ChequeLineTakenBack(paid []*Payment, id ID, chequeID string, presentation int) bool {
	return slices.ContainsFunc(paid, func(p *Payment) bool {
		if p.Kind() != KindChequeReturn {
			return false
		}
		if of := p.ReversesPaymentID(); !of.IsZero() {
			return of == id
		}
		return p.ChequeID() == chequeID && p.ChequePresentation() == presentation
	})
}
