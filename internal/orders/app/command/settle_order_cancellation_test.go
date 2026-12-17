package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement/cancelsettlementtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// settleRig is the cancel rig with the settlement's own books: its ledger, the payments, the advance refunds and the
// credit notes.
type settleRig struct {
	*cancelRig
	settlements *cancelsettlementtest.FakeRepository
	payments    *paymenttest.FakeRepository
	refunds     *advancerefundtest.FakeRepository
}

func newSettleRig(t *testing.T) *settleRig {
	t.Helper()
	return &settleRig{cancelRig: newCancelRig(t), settlements: cancelsettlementtest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(),
		refunds: advancerefundtest.NewFakeRepository()}
}

func (r *settleRig) settler() command.SettleOrderCancellationHandler {
	return command.NewSettleOrderCancellationHandler(fakeUoW{}, r.tokenRig.money, command.SettleOrderCancellationDeps{
		Orders: r.orders, Settlements: r.settlements, Receipts: r.receipts, Payments: r.payments, Refunds: r.refunds, Numbers: r.numbers,
		OnOrder: r.money, Receivables: r.ledger, Terms: fakeTerms{days: 30, offset: 330},
		Notes: command.MintCreditNoteDeps{CreditNotes: creditnotetest.NewFakeRepository(), Invoices: r.invoices,
			Allocator: invoicenumbertest.NewFakeAllocator(), Now: now, NewCreditNoteID: func() creditnote.ID { return creditnote.ID(uuid.NewString()) }},
		NewPaymentID: func() payment.ID { return payment.ID(uuid.NewString()) }, NewReceiptID: func() receipt.ID { return receipt.ID(uuid.NewString()) },
		NewRefundID: func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) },
	}, now)
}

// stepOf is the settlement's command from the rig order's cancelled event (as the order_cancelled subscriber maps it).
func (r *settleRig) stepOf(t *testing.T) command.SettleOrderCancellationCommand {
	t.Helper()
	for _, e := range r.orders.DrainedEvents {
		if c, ok := e.(order.CancelledEvent); ok && c.OrderID == r.orderID {
			return command.SettleOrderCancellationCommand{TenantID: r.tid, OrderID: c.OrderID, PriorState: c.PriorState, Reason: c.Reason,
				Money: c.Money, Refund: c.Refund, By: c.CancelledByMembership, OperatorPersonID: c.CancelledByOperatorPersonID}
		}
	}
	t.Fatal("the order has no cancelled event")
	return command.SettleOrderCancellationCommand{}
}

// The settlement's command is the order's cancelled event: an event without its member, with a money choice outside the
// set, or a refund instruction that does not go with the choice (or names no method that pays back, or a reference a
// payment cannot hold) is order.ErrInvalid (a malformed event, never retried); an order that is not there
// order.ErrNotFound. Nothing is written.
func TestSettleOrderCancellation_RefusesAMalformedEvent(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	good := command.SettleOrderCancellationCommand{TenantID: r.tid, OrderID: r.orderID, PriorState: order.StateTokenPaid, Reason: "x", By: r.by}
	refund := &order.RefundInstruction{Method: string(payment.MethodNEFT), RefundedOn: day("2026-06-01")}
	for name, mutate := range map[string]func(*command.SettleOrderCancellationCommand){
		"no member":                   func(c *command.SettleOrderCancellationCommand) { c.By = "" },
		"a choice outside the set":    func(c *command.SettleOrderCancellationCommand) { c.Money = "give_away" },
		"a refund without its choice": func(c *command.SettleOrderCancellationCommand) { c.Refund = refund },
		"a refund without its instruction": func(c *command.SettleOrderCancellationCommand) {
			c.Money = order.MoneyRefund
		},
		"a refund by order transfer": func(c *command.SettleOrderCancellationCommand) {
			c.Money, c.Refund = order.MoneyRefund, &order.RefundInstruction{Method: string(payment.MethodOrderTransfer), RefundedOn: refund.RefundedOn}
		},
		"a refund reference the payments cannot hold": func(c *command.SettleOrderCancellationCommand) {
			c.Money, c.Refund = order.MoneyRefund, &order.RefundInstruction{Method: refund.Method, Reference: "UTR\x00", RefundedOn: refund.RefundedOn}
		},
	} {
		cmd := good
		mutate(&cmd)
		require.ErrorIs(t, r.settler().Handle(t.Context(), cmd), order.ErrInvalid, name)
	}
	gone := good
	gone.OrderID = order.ID(uuid.NewString())
	require.ErrorIs(t, r.settler().Handle(t.Context(), gone), order.ErrNotFound)
	require.Zero(t, r.settlements.Len())
}

// On fakes: an operator cancels a token_paid order holding a token of 30,000 and keeps the money as an advance. The
// settlement releases the token (order_cancelled) and records it settled, 30,000 kept, authored by the operator's person
// (the author pair). A redelivery finds the settlement and does nothing.
func TestSettleOrderCancellation_OperatorsCancelIsAuthoredByTheOperator(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	token := r.heldToken(t, 30_000)
	cmd := r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil)
	cmd.OperatorPersonID = r.operator
	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), cmd))
	step := r.stepOf(t)
	require.Equal(t, r.operator, step.OperatorPersonID)
	require.NoError(t, r.settler().Handle(t.Context(), step))

	s, err := r.settlements.GetByID(t.Context(), r.tid, cancelsettlement.ID(r.orderID))
	require.NoError(t, err)
	require.Equal(t, cancelsettlement.Settled, s.Outcome())
	require.EqualValues(t, 30_000, s.KeptPaise())
	require.Equal(t, creditapplication.Author{OperatorPersonID: r.operator}, s.Author())
	got := r.receipt(t, token)
	require.Equal(t, receipt.EarmarkReleased, got.Earmark())
	require.Equal(t, receipt.ReleaseOrderCancelled, got.EarmarkReason())

	require.NoError(t, r.settler().Handle(t.Context(), step), "redelivered")
	require.Equal(t, 1, r.settlements.Len())
}

// AC3b B: "Try again" of a stalled cancellation sends the settlement's request again from the order: the same request, the
// stall clock restarted. Once the settlement is recorded, or the order is not cancelled, nothing is pending.
func TestResendOrderCancellation(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	resend := command.NewResendOrderCancellationHandler(r.orders, r.settlements, now)

	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendOrderCancellationCommand{TenantID: r.tid, OrderID: r.orderID}), command.ErrNothingPending,
		"not cancelled: nothing is pending")

	r.heldToken(t, 30_000)
	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil)))
	first := r.stepOf(t)
	r.orders.DrainedEvents = nil

	require.NoError(t, resend.Handle(t.Context(), command.ResendOrderCancellationCommand{TenantID: r.tid, OrderID: r.orderID}))
	require.Len(t, r.orders.DrainedEvents, 1, "the request is sent again")
	require.Equal(t, first, r.stepOf(t), "as it was: the same cancel, from the order")

	require.NoError(t, r.settler().Handle(t.Context(), first))
	r.orders.DrainedEvents = nil
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendOrderCancellationCommand{TenantID: r.tid, OrderID: r.orderID}), command.ErrNothingPending,
		"settled: nothing is pending")
	require.Empty(t, r.orders.DrainedEvents)

	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendOrderCancellationCommand{TenantID: r.tid, OrderID: order.ID(uuid.NewString())}), order.ErrNotFound)
}
