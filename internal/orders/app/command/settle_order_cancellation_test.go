package command_test

import (
	"context"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement/cancelsettlementtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// settleRig is the cancel rig with the settlement's own books: its ledger, the payments, the advance refunds and the
// credit notes.
type settleRig struct {
	*cancelRig
	settlements *cancelsettlementtest.FakeRepository
	payments    *paymenttest.FakeRepository
	refunds     *advancerefundtest.FakeRepository
	noteEvents  fakeEnqueuer
}

func newSettleRig(t *testing.T) *settleRig {
	t.Helper()
	return &settleRig{cancelRig: newCancelRig(t), settlements: cancelsettlementtest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(),
		refunds: advancerefundtest.NewFakeRepository()}
}

func (r *settleRig) settler() command.SettleOrderCancellationHandler {
	return command.NewSettleOrderCancellationHandler(fakeUoW{}, r.tokenRig.money, command.SettleOrderCancellationDeps{
		Orders: r.orders, Settlements: r.settlements, Receipts: r.receipts, Payments: r.payments, Refunds: r.refunds, Numbers: r.numbers,
		OnOrder: r.money, Receivables: r.ledger, Terms: fakeTerms{days: 30, offset: 330}, Parties: invoicetest.Parties{},
		Notes: command.MintCreditNoteDeps{Events: &r.noteEvents, CreditNotes: creditnotetest.NewFakeRepository(), Invoices: r.invoices,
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

// An event without its company or its order is order.ErrInvalid (a malformed event, never retried); an order that is not there
// order.ErrNotFound. Nothing is written. (The money facts are judged on the order's stored request: see
// TestSettleOrderCancellation_ChecksTheOrdersStoredRequestNotTheEvents.)
func TestSettleOrderCancellation_RefusesAMalformedEvent(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	good := command.SettleOrderCancellationCommand{TenantID: r.tid, OrderID: r.orderID, PriorState: order.StateTokenPaid, Reason: "x", By: r.by}
	for name, mutate := range map[string]func(*command.SettleOrderCancellationCommand){
		"no company": func(c *command.SettleOrderCancellationCommand) { c.TenantID = "" },
		"no order":   func(c *command.SettleOrderCancellationCommand) { c.OrderID = "" },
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
	require.Empty(t, r.noteEvents.events, "no invoice, no note")
}

// AC3b B: "Try again" of a stalled cancellation sends the settlement's request again from the order: the same request, the
// stall clock restarted. Once the settlement is recorded, or the order is not cancelled, nothing is pending.
// try-again: cancel_settlement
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

// AC3b fix wave m1: the settlement is judged on the order's stored cancel request, the one source it reads (fromTheOrder): an
// event that carries other, even malformed, money facts than the order does not change what is settled or refuse it, and an
// order that was never cancelled is order.ErrInvalid whatever the event says.
func TestSettleOrderCancellation_ChecksTheOrdersStoredRequestNotTheEvents(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	token := r.heldToken(t, 30_000)
	require.ErrorIs(t, r.settler().Handle(t.Context(), command.SettleOrderCancellationCommand{TenantID: r.tid, OrderID: r.orderID, PriorState: order.StateTokenPaid, Reason: "x",
		Money: order.MoneyKeepAsAdvance, By: r.by}), order.ErrInvalid, "never cancelled")

	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil)))
	step := r.stepOf(t)
	step.Money, step.Refund = "give_away", &order.RefundInstruction{Method: string(payment.MethodOrderTransfer), RefundedOn: day("2026-06-01")} // a stale or malformed event
	require.NoError(t, r.settler().Handle(t.Context(), step))
	s, err := r.settlements.GetByID(t.Context(), r.tid, cancelsettlement.ID(r.orderID))
	require.NoError(t, err)
	require.Equal(t, cancelsettlement.Settled, s.Outcome())
	require.EqualValues(t, 30_000, s.KeptPaise(), "what the order's own cancel chose")
	require.Equal(t, receipt.EarmarkReleased, r.receipt(t, token).Earmark())
}

// liveTokens answers every token live: the confirms that use it hold no token money that went away.
type liveTokens struct{}

func (liveTokens) LiveTokenPaise(context.Context, tenancy.ID, order.TokenRef) (int64, error) {
	return math.MaxInt64, nil
}

// An order cancelled once invoiced gets one cancellation note for the invoice's total; a redelivery issues no second one.
func TestSettleOrderCancellation_AnInvoicedOrderGetsOneCancellationNote(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	r.confirm(t)
	r.pack(t)
	_, err := command.NewInvoiceOrderHandler(fakeUoW{}, r.orders, r.invoices, invoicenumbertest.NewFakeAllocator(),
		invoiceDeps(stockFresh(), r.orders), now, invID).Handle(t.Context(), command.InvoiceOrderCommand{TenantID: r.tid, OrderID: r.orderID, IssuedByMembership: r.by, Author: invoice.Issuer{MembershipID: r.by}})
	require.NoError(t, err)
	inv, err := r.invoices.GetByID(t.Context(), r.tid, invoice.ID(r.order(t).InvoiceID()))
	require.NoError(t, err)
	require.NoError(t, r.ledger.RefreshReceivable(t.Context(), r.tid, r.orderID)) // the invoice's event has run
	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd("", nil)))
	step := r.stepOf(t)

	require.NoError(t, r.settler().Handle(t.Context(), step))
	require.NoError(t, r.settler().Handle(t.Context(), step), "redelivered")

	require.Len(t, r.noteEvents.events, 1)
	note, ok := r.noteEvents.events[0].(integrationevents.CreditNoteIssuedV1)
	require.True(t, ok)
	require.Equal(t, "cancellation_note", note.Kind)
	require.Equal(t, inv.GrandTotalPaise(), note.AmountPaise)
	require.Equal(t, 1, r.settlements.Len())
}
