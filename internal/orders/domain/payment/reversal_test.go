package payment_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

func reversalInput() payment.ReversalInput {
	return payment.ReversalInput{
		ID:     payment.ID(ids.NewV7().String()),
		Reason: "  refund was never paid out  ",
		By:     memberid.ID(ids.NewV7().String()),
		At:     fixedNow().Add(time.Hour),
	}
}

func paymentOfKind(t *testing.T, kind payment.Kind) *payment.Payment {
	t.Helper()
	in := sampleNewInput(t)
	in.Kind, in.Method = kind, payment.MethodUPI
	if kind == payment.KindRefund {
		in.ChequeID, in.ChequePresentation = "", 0
	}
	p, err := payment.New(in)
	if err != nil {
		t.Fatalf("New(%s): %v", kind, err)
	}
	return p
}

// A correction adds a row and erases none: a wrong refund is undone by a refund_reversal of the same money, a wrong
// clearance by a cheque_return of the line, each naming the row it reverses.
func TestReverse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ of, want payment.Kind }{
		"refund":              {payment.KindRefund, payment.KindRefundReversal},
		"cleared cheque line": {payment.KindFull, payment.KindChequeReturn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			of, in := paymentOfKind(t, tc.of), reversalInput()
			got, err := payment.NewReversal(of, in)
			if err != nil {
				t.Fatalf("Reverse: %v", err)
			}
			if got.Kind() != tc.want || got.ReversesPaymentID() != of.ID() || got.AmountPaise() != of.AmountPaise() ||
				got.OrderID() != of.OrderID() || got.TenantID() != of.TenantID() || got.Method() != of.Method() ||
				got.ChequeID() != of.ChequeID() || got.ChequePresentation() != of.ChequePresentation() {
				t.Fatalf("reversal = %+v of %+v", got, of)
			}
			if got.ExternalReference() != "" || got.Notes() != "refund was never paid out" ||
				got.RecordedByMembership() != in.By || !got.ReceivedAt().Equal(in.At) {
				t.Fatalf("reversal = %+v", got)
			}
			if net := payment.NetPaise([]*payment.Payment{of, got}); net != 0 {
				t.Fatalf("net after the reversal = %d, want 0", net)
			}
		})
	}
}

func TestReverse_Refusals(t *testing.T) {
	t.Parallel()
	refund := paymentOfKind(t, payment.KindRefund)
	reversal, err := payment.NewReversal(refund, reversalInput())
	if err != nil {
		t.Fatalf("Reverse: %v", err)
	}
	if _, err := payment.NewReversal(reversal, reversalInput()); !errors.Is(err, payment.ErrNotReversible) {
		t.Fatalf("reversing a reversal: %v", err)
	}
	short := reversalInput()
	short.Reason = "too short"
	if _, err := payment.NewReversal(refund, short); !errors.Is(err, payment.ErrInvalid) {
		t.Fatalf("short reason: %v", err)
	}
	byCheque := sampleNewInput(t)
	byCheque.Kind, byCheque.ChequeID, byCheque.ChequePresentation = payment.KindRefund, "", 0
	paid, err := payment.New(byCheque)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := payment.NewReversal(paid, reversalInput()); err != nil {
		t.Fatalf("reversing a refund paid by cheque: %v", err)
	}
	byHand := sampleNewInput(t)
	byHand.Kind, byHand.Method = payment.KindRefundReversal, payment.MethodUPI
	byHand.ChequeID, byHand.ChequePresentation = "", 0
	if _, err := payment.New(byHand); !errors.Is(err, payment.ErrInvalid) {
		t.Fatalf("a refund reversal recorded by hand: %v", err)
	}
}
