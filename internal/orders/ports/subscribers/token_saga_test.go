package subscribers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer/tokenanswertest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// sagaEvents records what the order's transactions enqueue.
type sagaEvents struct{ events []integrationevents.Event }

func (s *sagaEvents) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	s.events = append(s.events, evs...)
	return nil
}

// The subscriber carries the token between the money and the order: a receipt recorded for an order reaches the order
// (accepted), the acceptance holds it, a refusal releases it. A plain receipt is not the saga's. A malformed event (an
// unknown receipt, a receipt of another order, an unknown reason) can never succeed: dead-lettered, not retried.
func TestTokenSagaSubscriber_CarriesTheTokenBetweenTheMoneyAndTheOrder(t *testing.T) {
	t.Parallel()
	tid, actor, lead := uuid.New(), memberid.ID(uuid.NewString()), uuid.NewString()
	orders, receipts, events := ordertest.NewFakeRepository(), receipttest.NewFakeRepository(), &sagaEvents{}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tenancy.ID(tid.String()),
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(lead),
		ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100}},
		CreatedByMembershipID: actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, orders.Add(t.Context(), o))
	token := func(orderID string) *receipt.Receipt {
		r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: tenancy.ID(tid.String()), NumberSeq: 1, CustomerLeadID: lead,
			AmountPaise: 50, Method: payment.MethodUPI, ReceivedOn: now(), OrderID: orderID, By: actor, Now: now()})
		require.NoError(t, err)
		require.NoError(t, receipts.Add(t.Context(), r))
		return r
	}
	tokens := command.TokenMoney{Receipts: receipts, Applications: creditapplicationtest.NewFakeRepository(), Balances: creditapplicationtest.NewFakeBalances(),
		Invoices: invoicetest.NewFakeRepository(), Terms: fakeTerms{}, Now: now, NewApplicationID: func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }}
	s := subscribers.NewTokenSagaSubscriber(
		command.NewAcceptTokenReceiptHandler(fakeUoW{}, orders, receipts, tokenanswertest.NewFakeRepository(), events, now),
		command.NewHoldEarmarkHandler(fakeUoW{}, &fakeMoneyLock{}, tokens),
		command.NewReleaseEarmarkHandler(fakeUoW{}, &fakeMoneyLock{}, orders, receipts, now))
	recorded := func(r *receipt.Receipt) *integrationevents.ReceiptRecordedV2 {
		return &integrationevents.ReceiptRecordedV2{TenantIDClaim: tid, ReceiptID: r.ID().String(), CustomerLeadID: lead, AmountPaise: 50,
			OnAccountPaise: 50, OrderID: r.OrderID(), ByMembershipID: actor.String(), RecordedByMembershipID: actor.String(), OccurredAtUTC: now()}
	}

	plain := token("")
	require.NoError(t, s.HandleReceiptRecorded(t.Context(), recorded(plain)))
	require.Empty(t, events.events, "a receipt for no order is not the saga's")

	first := token(o.ID().String())
	require.NoError(t, s.HandleReceiptRecorded(t.Context(), recorded(first)))
	require.Len(t, events.events, 1)
	accepted, ok := events.events[0].(integrationevents.OrderTokenAcceptedV1)
	require.True(t, ok)
	require.NoError(t, s.HandleAccepted(t.Context(), &accepted))
	got, _ := receipts.GetByID(t.Context(), tenancy.ID(tid.String()), first.ID())
	require.Equal(t, receipt.EarmarkHeld, got.Earmark())

	second := token(o.ID().String())
	require.NoError(t, s.HandleReceiptRecorded(t.Context(), recorded(second)))
	require.Len(t, events.events, 2)
	refused, ok := events.events[1].(integrationevents.OrderTokenRefusedV1)
	require.True(t, ok)
	require.Equal(t, string(receipt.ReleaseTokenAlreadyRecorded), refused.Reason)
	require.NoError(t, s.HandleRefused(t.Context(), &refused))
	got, _ = receipts.GetByID(t.Context(), tenancy.ID(tid.String()), second.ID())
	require.Equal(t, receipt.EarmarkReleased, got.Earmark())

	unknown := recorded(first)
	unknown.ReceiptID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(s.HandleReceiptRecorded(t.Context(), unknown)), "a receipt that is not there")
	otherOrder := accepted
	otherOrder.OrderID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(s.HandleAccepted(t.Context(), &otherOrder)), "a receipt of another order")
	badReason := refused
	badReason.Reason = "changed_mind"
	require.True(t, messaging.IsNonRetryable(s.HandleRefused(t.Context(), &badReason)), "an unknown reason")
}

// Task 3 review M1: an order packed by LeadKart's operator person inside the company's operator scope is auto-invoiced
// by that person (the issuer pair), not by the session's synthetic membership, so the invoice and the token's
// application name the real author.
func TestAutoInvoice_AnOperatorsPackIsIssuedByTheOperatorPerson(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	operator := uuid.NewString()
	require.NoError(t, f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
		PackedAtUTC: now(), PackedByMembershipID: f.actor.String(), PackedByOperatorPersonID: operator,
	}))
	inv, err := f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	require.Equal(t, invoice.Issuer{OperatorPersonID: operator}, inv.Issuer())
}

// Review G2c B2: an order-lifecycle handler is replayed automatically only where a late delivery cannot apply a step
// to an order that has moved on. The policy replica stores a newer version only; ConsignmentDelivered no-ops on an
// order already delivered or later (TestConsignmentDelivered_RedeliveryIsANoOp); the cancel settlement (re-review N4)
// is one settlement per order (its key), read under P before any step, so a replayed order_cancelled of a settled
// order does nothing, and one that never settled settles the terminal order. Auto-invoice, consignment-created and
// the held rows wait for a person.
func TestHandlers_OnlyThePolicyReplicaTheDeliveryAndTheCancelSettlementAreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.Handlers(
		&subscribers.AutoInvoiceSubscriber{}, &subscribers.ConsignmentCreatedSubscriber{},
		&subscribers.ConsignmentDeliveredSubscriber{}, &subscribers.ConsignmentDeliveryCorrectedSubscriber{}, &subscribers.CancelCompensationSubscriber{},
		&subscribers.PolicyChangedSubscriber{}, &subscribers.HeldRowsReleasedSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerCancelCompensation, subscribers.HandlerPolicyChanged, subscribers.HandlerPolicyRepublished, subscribers.HandlerConsignmentDelivered, subscribers.HandlerDeliveryCorrected},
		messaging.ReplaySafeHandlerNames(handlers))
}

// X4E-3: the three handlers of Orders' dispatch saga are replay-safe: the ledger has decided or nothing has.
func TestDispatchSagaHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.DispatchSagaHandlers(&subscribers.DispatchSagaSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerDispatchRequested, subscribers.HandlerOrderStockShipped, subscribers.HandlerOrderStockShipRefused},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.DispatchRequested", subscribers.HandlerDispatchRequested)
	require.Equal(t, "orders.subscribers.OrderStockShipped", subscribers.HandlerOrderStockShipped)
	require.Equal(t, "orders.subscribers.OrderStockShipRefused", subscribers.HandlerOrderStockShipRefused)
	require.Empty(t, subscribers.DispatchSagaHandlers(nil))
}

// Apply credit plan 2 T2 (F5, F12): both cheque token handlers are replay-safe once the take checks, under the order's
// lock, that the line was not returned; the return reopens only the token that very payment paid.
func TestChequeTokenHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.ChequeTokenHandlers(&subscribers.ChequeTokenSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerTakeChequeToken, subscribers.HandlerReturnChequeToken},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.TakeChequeToken", subscribers.HandlerTakeChequeToken)
	require.Equal(t, "orders.subscribers.ReturnChequeToken", subscribers.HandlerReturnChequeToken)
	require.Empty(t, subscribers.ChequeTokenHandlers(nil))
}

// Apply credit plan 2 T7 (Task 3 review M2): the invoice's money step is replay-safe once the held token's application
// is guarded by the receipt's earmark (only a held receipt is applied, under its row lock), so a dead-lettered
// orders.invoice_issued.v1 replays by itself and the exposure's bounded window closes.
func TestInvoiceReceivableHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.InvoiceReceivableHandlers(&subscribers.InvoiceReceivableSubscriber{})

	require.Equal(t, []string{subscribers.HandlerOpenInvoiceReceivable}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.OpenInvoiceReceivable", subscribers.HandlerOpenInvoiceReceivable)
	require.Empty(t, subscribers.InvoiceReceivableHandlers(nil))
}

// Apply credit plan 2 T7: the token saga's three handlers are replay-safe: the order takes only a pending receipt and
// answers accepted again for the ref it holds; the money side holds only a pending receipt, applies only a held one and
// releases only a pending one, each under its row lock.
func TestTokenSagaHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.TokenSagaHandlers(&subscribers.TokenSagaSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerAcceptTokenReceipt, subscribers.HandlerHoldEarmark, subscribers.HandlerReleaseEarmark},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.AcceptTokenReceipt", subscribers.HandlerAcceptTokenReceipt)
	require.Equal(t, "orders.subscribers.HoldEarmark", subscribers.HandlerHoldEarmark)
	require.Equal(t, "orders.subscribers.ReleaseEarmark", subscribers.HandlerReleaseEarmark)
	require.Empty(t, subscribers.TokenSagaHandlers(nil))
}

// F12: the stock-released step is replay-safe: it clears only the release the order still waits for, so a late answer
// is a no-op or the answer the order waits for, and a lost one leaves the order unable to confirm for good.
func TestStockReleasedHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.StockReleasedHandlers(&subscribers.StockReleasedSubscriber{})
	require.Equal(t, []string{subscribers.HandlerStockReleased}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.StockReleased", subscribers.HandlerStockReleased)
	require.Empty(t, subscribers.StockReleasedHandlers(nil))
}

// Apply credit plan 2 T9: the order's step of a receipt cancel is replay-safe: its ledger decides (a recorded step is
// never run again), and a late first delivery runs on the order as it is then, recording failed when the order moved on
// or the money changed, never applying a choice the order can no longer take.
func TestReceiptCancelledHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.ReceiptCancelledHandlers(&subscribers.ReceiptCancelledSubscriber{})
	require.Equal(t, []string{subscribers.HandlerApplyReceiptCancel}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.ApplyReceiptCancel", subscribers.HandlerApplyReceiptCancel)
	require.Empty(t, subscribers.ReceiptCancelledHandlers(nil))
}

// W1 sales rules: both stock answers are replay-safe: the order takes one only while it awaits the request it names.
func TestStockAnswersHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.StockAnswersHandlers(&subscribers.StockAnswersSubscriber{})
	require.ElementsMatch(t,
		[]string{subscribers.HandlerStockReserved, subscribers.HandlerStockReservationFailed},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.StockReserved", subscribers.HandlerStockReserved)
	require.Equal(t, "orders.subscribers.StockReservationFailed", subscribers.HandlerStockReservationFailed)
	require.Empty(t, subscribers.StockAnswersHandlers(nil))
}
