package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// A payment entered with its bills writes their applications in its transaction: one batch from the new payment,
// applied on the day it was paid, by the person who entered it; the rest stays on account.
func TestRecordPayment_ApplicationsAtEntry(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	b := w.openBillOf(sup.String(), 8000, bill.ReviewOK, "")

	out, err := w.payHandler(0).Handle(t.Context(), w.pay(sup, 10000, payment.MethodNEFT, toBill(b.String(), 6000)))
	require.NoError(t, err)

	require.EqualValues(t, 4000, w.payments.Payments[out.PaymentID].OnAccountPaise())
	require.EqualValues(t, 6000, w.bills.Bills[b].Paid())
	require.EqualValues(t, 2000, w.bills.Bills[b].Outstanding())
	require.Equal(t, 1, w.apps.Batches)
	require.Len(t, w.apps.Rows, 1)
	for _, a := range w.apps.Rows {
		require.Equal(t, creditapplication.SourcePayment, a.SourceKind())
		require.Equal(t, out.PaymentID.String(), a.SourceID())
		require.Equal(t, sup.String(), a.PartyID())
		require.Equal(t, creditapplication.TargetBill, a.TargetKind())
		require.Equal(t, b.String(), a.TargetID())
		require.EqualValues(t, 6000, a.AmountPaise())
		require.Equal(t, creditToday, a.AppliedOn(), "applied on the day it was paid (fixedNow)")
		require.Equal(t, creditapplication.Author{MembershipID: w.actor}, a.Author())
	}
}

func TestRecordPayment_NoApplicationsWritesNoBatch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)

	out, err := w.payHandler(0).Handle(t.Context(), w.pay(sup, 10000, payment.MethodNEFT))
	require.NoError(t, err)

	require.EqualValues(t, 10000, w.payments.Payments[out.PaymentID].OnAccountPaise(), "all of it is an advance on account")
	require.Zero(t, w.apps.Batches)
	require.Empty(t, w.apps.Rows)
}

// The applications' shape is refused before any row is read: a malformed application to a supplier that is not
// there answers its shape, not the missing supplier (the order RecordPaymentHandler.Handle documents).
func TestRecordPayment_ShapeIsRefusedBeforeTheSupplier(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	_, err := w.payHandler(0).Handle(t.Context(), w.pay(supplier.ID(newID()), 10000, payment.MethodNEFT, toBill("b-1", 10)))
	require.ErrorIs(t, err, creditapplication.ErrInvalid)
	require.NotErrorIs(t, err, supplier.ErrNotFound)
	_, err = w.payHandler(0).Handle(t.Context(), w.pay(supplier.ID(newID()), 10000, payment.MethodNEFT, toBill(newID(), 10)))
	require.ErrorIs(t, err, supplier.ErrNotFound, "a well-shaped application to a missing supplier answers the supplier")
}

// P1 (owner 2026-12-16): a non-empty reference the company already recorded is refused by the payment's insert; an
// empty one repeats freely. That the repeat writes nothing and takes no number is the integration test's to prove
// (TestRecordPayment_ARepeatedReferenceIsRefused).
func TestRecordPayment_ARepeatedReferenceIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	first, again := w.pay(sup, 10000, payment.MethodNEFT), w.pay(sup, 5000, payment.MethodNEFT)
	again.Reference = first.Reference
	_, err := w.payHandler(0).Handle(t.Context(), first)
	require.NoError(t, err)
	_, err = w.payHandler(0).Handle(t.Context(), again)
	require.ErrorIs(t, err, payment.ErrDuplicateReference)
	require.Len(t, w.payments.Payments, 1)

	for range 2 {
		cmd := w.pay(sup, 5000, payment.MethodNEFT)
		cmd.Reference = ""
		_, err = w.payHandler(0).Handle(t.Context(), cmd)
		require.NoError(t, err, "an empty reference repeats freely")
	}
}

// O1 (controller ruling 2026-12-16): one live payment per reference. A cancelled payment's reference does not count,
// so a payment keyed wrong is cancelled and recorded again with the same UTR; a second live one is refused.
func TestRecordPayment_ACancelledPaymentsReferenceMayBeRecordedAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	first := w.pay(sup, 10000, payment.MethodNEFT)
	out, err := w.payHandler(0).Handle(t.Context(), first)
	require.NoError(t, err)
	require.NoError(t, w.payments.Payments[out.PaymentID].Cancel("keyed wrong", creditapplication.Author{MembershipID: w.actor}, fixedNow))

	again := w.pay(sup, 10000, payment.MethodNEFT)
	again.Reference = first.Reference
	_, err = w.payHandler(0).Handle(t.Context(), again)
	require.NoError(t, err, "the cancelled payment's reference is free")
	_, err = w.payHandler(0).Handle(t.Context(), again)
	require.ErrorIs(t, err, payment.ErrDuplicateReference, "one live payment per reference")
}
