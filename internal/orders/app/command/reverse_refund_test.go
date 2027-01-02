package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
)

// A refund recorded by mistake is undone by a second row under the customer's money lock, once.
func TestReverseRefund(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	orders, payments := ordertest.NewFakeRepository(), paymenttest.NewFakeRepository()
	orderID := approvedOrder(t, orders, tid, actor)
	record := command.NewRecordPaymentHandler(fakeUoW{}, &fakeMoneyLock{}, orders, payments,
		fixedFacts{order.MoneyFacts{NetPaymentsPaise: 80000}}, now, fakeTerms{days: 30}, payID)
	refund, err := record.Handle(t.Context(), command.RecordPaymentCommand{TenantID: tid, OrderID: orderID, Kind: "refund",
		Method: "upi", AmountPaise: 100, RecordedByMembership: actor})
	require.NoError(t, err)

	money := &fakeMoneyLock{}
	h := command.NewReverseRefundHandler(fakeUoW{}, money, orders, payments, now, payID)
	cmd := command.ReverseRefundCommand{TenantID: tid, OrderID: orderID, PaymentID: refund.PaymentID,
		Reason: "the refund was never paid", By: actor}

	other := cmd
	other.OrderID = approvedOrder(t, orders, tid, actor)
	_, err = h.Handle(t.Context(), other)
	require.ErrorIs(t, err, payment.ErrNotFound, "a payment of another order")

	id, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	got := payments.Store[id]
	require.Equal(t, payment.KindRefundReversal, got.Kind())
	require.Equal(t, refund.PaymentID, got.ReversesPaymentID())
	require.NotEmpty(t, money.locked, "the customer's money lock")

	_, err = h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, payment.ErrAlreadyReversed)

	again := cmd
	again.PaymentID = id
	_, err = h.Handle(t.Context(), again)
	require.ErrorIs(t, err, payment.ErrNotReversible, "a reversal is not reversed")
}
