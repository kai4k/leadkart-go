//go:build integration

// arch-test:raw-sql-reason — holds the order's row lock from the test's own connection so the cancel's
// lock order (order, then customer) can be proved by what queues behind it; no generated query takes
// and holds a lock.
// arch-test:no-timeout-needed — per-test clone database; RequireQueued bounds every wait, and each holder is released.
// arch-test:sql-contract — an order's cancel with money on it on real Postgres: the cancel reads the money under the
// order's lock and the customer's (O then P), the settlement moves it under P once (the cancellation note, the released
// earmarks, an advance refund, a refund payment or the transfer pair), records its outcome once, and a refund on an
// order is capped under P.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// cancelOrder cancels the order by the books' member in the unit of work, with the money choice and refund given.
func (b moneyBooks) cancelOrder(uow pg.UnitOfWork, o *order.Order, money order.MoneyChoice, refund *order.RefundInstruction) error {
	return command.NewCancelOrderHandler(uow, adapters.NewOrderRepository(b.pool, b.tx), b.accounts(), adapters.NewOrderMoney(b.pool, b.tx),
		adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now).Handle(b.ctx, command.CancelOrderCommand{TenantID: b.tid, OrderID: o.ID(),
		Reason: "customer withdrew", CancelledByMembership: b.actor, Money: money, Refund: refund, CanRefund: true})
}

// settler is the cancel's settlement on real books, as the worker wires it.
func (b moneyBooks) settler(uow pg.UnitOfWork) command.SettleOrderCancellationHandler {
	return command.NewSettleOrderCancellationHandler(uow, b.accounts(), command.SettleOrderCancellationDeps{
		Orders: adapters.NewOrderRepository(b.pool, b.tx), Settlements: adapters.NewCancelSettlementRepository(b.pool, b.tx), Receipts: b.receipts(),
		Payments: adapters.NewPaymentRepository(b.pool, b.tx), Refunds: b.refunds(), Numbers: adapters.NewDocumentNumberAllocator(b.pool),
		OnOrder: adapters.NewOrderMoney(b.pool, b.tx), Receivables: adapters.NewReceivableStore(b.pool, b.tx),
		Terms: adapters.NewPolicyReplicaRepository(b.pool, b.tx),
		Notes: command.MintCreditNoteDeps{CreditNotes: adapters.NewCreditNoteRepository(b.pool, b.tx), Invoices: adapters.NewInvoiceRepository(b.pool, b.tx),
			Allocator: adapters.NewInvoiceNumberAllocator(b.pool), Now: time.Now, NewCreditNoteID: func() creditnote.ID { return creditnote.ID(uuid.NewString()) }},
		NewPaymentID: b.newPayID, NewReceiptID: func() receipt.ID { return receipt.ID(uuid.NewString()) },
		NewRefundID: func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) },
	}, time.Now)
}

// cancelledStep is the settlement's command for the order, as the order_cancelled subscriber builds it from the event in
// the outbox (the company's one cancel since the outbox was last drained).
func (b moneyBooks) cancelledStep(o *order.Order) command.SettleOrderCancellationCommand {
	b.t.Helper()
	var found []integrationevents.OrderCancelledV1
	for _, e := range ordersOutboxOf[integrationevents.OrderCancelledV1](b.t, b.tid) {
		if e.OrderID == o.ID().String() {
			found = append(found, e)
		}
	}
	require.Len(b.t, found, 1, "one order_cancelled for the order")
	e := found[0]
	cmd := command.SettleOrderCancellationCommand{TenantID: b.tid, OrderID: o.ID(), PriorState: order.State(e.PriorState), Reason: e.Reason,
		Money: order.MoneyChoice(e.Money), By: membership.ID(e.CancelledByMembership), OperatorPersonID: e.CancelledByOperatorPersonID}
	if r := e.Refund; r != nil {
		cmd.Refund = &order.RefundInstruction{Method: r.Method, Reference: r.Reference, RefundedOn: r.RefundedOn}
	}
	return cmd
}

// settle runs the settlement of the step.
func (b moneyBooks) settle(step command.SettleOrderCancellationCommand) {
	b.t.Helper()
	require.NoError(b.t, b.settler(b.tx).Handle(b.ctx, step))
}

// settlementOf is the order's recorded settlement.
func (b moneyBooks) settlementOf(o *order.Order) *cancelsettlement.Settlement {
	b.t.Helper()
	s, err := adapters.NewCancelSettlementRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, cancelsettlement.ID(o.ID()))
	require.NoError(b.t, err)
	return s
}

// paymentsOf is the order's payments by kind, amounts summed.
func (b moneyBooks) paymentsOf(o *order.Order) map[payment.Kind]int64 {
	b.t.Helper()
	got, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
	require.NoError(b.t, err)
	out := map[payment.Kind]int64{}
	for _, p := range got {
		out[p.Kind()] += p.AmountPaise()
	}
	return out
}

// refundsOf is the advance refunds made by the order's cancel.
func (b moneyBooks) refundsOf(o *order.Order) []*advancerefund.Refund {
	b.t.Helper()
	got, err := b.refunds().ListByOrder(b.ctx, b.tid, o.ID().String())
	require.NoError(b.t, err)
	return got
}

// heldOn records a token receipt of amount for the order, has the order take it and holds it.
func (b moneyBooks) heldOn(o *order.Order, amount int64) receipt.ID {
	b.t.Helper()
	id := b.tokenReceipt(o, amount)
	b.acceptToken(o, id)
	b.holdToken(o, id)
	require.Equal(b.t, receipt.EarmarkHeld, b.receiptOf(id).Earmark())
	return id
}

// clearedCheque clears a cheque of amount allocated to the order and answers it.
func (b moneyBooks) clearedCheque(o *order.Order, amount int64) cheque.ID {
	b.t.Helper()
	id := b.chequeOf(o.CustomerLeadID().String(), true, amount, o)
	require.NoError(b.t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor}))
	return id
}

// refundToday is a refund instruction by NEFT dated the company's business day.
func (b moneyBooks) refundToday() *order.RefundInstruction {
	return &order.RefundInstruction{Method: string(payment.MethodNEFT), Reference: "UTR-" + uuid.NewString()[:8], RefundedOn: b.today}
}

// requireSettled is the order's settlement recorded settled with what was kept and refunded, by the books' member.
func (b moneyBooks) requireSettled(o *order.Order, money cancelsettlement.Money, kept, refunded int64) {
	b.t.Helper()
	s := b.settlementOf(o)
	require.Equal(b.t, cancelsettlement.Settled, s.Outcome())
	require.Equal(b.t, money, s.Money())
	require.Equal(b.t, kept, s.KeptPaise(), "kept")
	require.Equal(b.t, refunded, s.RefundedPaise(), "refunded")
	require.Equal(b.t, creditapplication.Author{MembershipID: b.actor}, s.Author())
}

// Spec "Cancelling with money on it", keep: a held token of 30,000 on a token_paid order; the person keeps the money as
// an advance. The settlement releases the receipt (order_cancelled), its money is the customer's credit to apply, and
// the settlement records 30,000 kept.
func TestSettleOrderCancellation_KeepAsAdvance(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	token := b.heldOn(o, 30_000)
	before := b.creditToApply(lead)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	b.settle(b.cancelledStep(o))

	r := b.receiptOf(token)
	require.Equal(t, receipt.EarmarkReleased, r.Earmark())
	require.Equal(t, receipt.ReleaseOrderCancelled, r.EarmarkReason())
	require.EqualValues(t, 30_000, r.OnAccountPaise())
	require.Equal(t, before+30_000, b.creditToApply(lead), "the released money is credit to apply")
	b.requireSettled(o, cancelsettlement.MoneyKeep, 30_000, 0)
	require.Empty(t, b.paymentsOf(o), "no transfer: the receipt is on account already")
}

// Ruling Q3 (all the money is kept): an order never invoiced, paid 5,000 by a cleared cheque and holding a token of
// 30,000. Keep: the cheque money moves onto the customer's account by the transfer pair (a transfer_out of 5,000 that nets
// the order to zero, and an RCT receipt by order_transfer, from the order, on account), the token is released; credit to
// apply rises by 35,000 and the settlement keeps 35,000. The receipt's receipt_recorded names the order it came from.
func TestSettleOrderCancellation_KeepsChequeMoneyAsAnAdvance(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	b.heldOn(o, 30_000)
	b.clearedCheque(o, 5_000)
	before := b.creditToApply(lead)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	step := b.cancelledStep(o)
	b.settle(step)

	require.Equal(t, map[payment.Kind]int64{payment.KindFull: 5_000, payment.KindTransferOut: 5_000}, b.paymentsOf(o), "the order nets to zero")
	facts, err := adapters.NewOrderMoney(b.pool, b.tx).GetOrderMoneyFacts(b.ctx, b.tid, o.ID().String(), "")
	require.NoError(t, err)
	require.Zero(t, facts.NetPaymentsPaise, "order_money.sql nets the transfer out against the cheque's payment")
	var recorded []integrationevents.ReceiptRecordedV2
	for _, e := range ordersOutboxOf[integrationevents.ReceiptRecordedV2](t, b.tid) {
		if e.FromOrderID != "" {
			recorded = append(recorded, e)
		}
	}
	require.Len(t, recorded, 1, "the transfer's receipt")
	require.Equal(t, o.ID().String(), recorded[0].FromOrderID)
	transfer := b.receiptOf(receipt.ID(recorded[0].ReceiptID))
	require.Equal(t, payment.MethodOrderTransfer, transfer.Method())
	require.Equal(t, o.ID().String(), transfer.FromOrderID())
	require.Equal(t, receipt.EarmarkNone, transfer.Earmark())
	require.EqualValues(t, 5_000, transfer.OnAccountPaise())
	require.True(t, strings.HasPrefix(transfer.Number(), "RCT-"))
	require.Equal(t, before+35_000, b.creditToApply(lead))
	b.requireSettled(o, cancelsettlement.MoneyKeep, 35_000, 0)
}

// F16: an order never invoiced, paid 5,000 by a cleared cheque; refund. The settlement writes a refund payment of the net
// payments, 5,000, by the instruction; no transfer.
func TestSettleOrderCancellation_RefundsChequeMoney(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	b.clearedCheque(o, 5_000)
	refund := b.refundToday()
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, refund))
	b.settle(b.cancelledStep(o))

	require.Equal(t, map[payment.Kind]int64{payment.KindFull: 5_000, payment.KindRefund: 5_000}, b.paymentsOf(o))
	got, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
	require.NoError(t, err)
	for _, p := range got {
		if p.Kind() == payment.KindRefund {
			require.Equal(t, payment.MethodNEFT, p.Method())
			require.Equal(t, refund.Reference, p.ExternalReference())
			require.Equal(t, b.actor, p.RecordedByMembership())
		}
	}
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 5_000)
}

// Refund now: a held token of 30,000. The settlement releases it and refunds all of it as an advance refund (RFD) naming
// the order, by the instruction: the receipt has 0 on account and 30,000 refunded.
func TestSettleOrderCancellation_RefundNow(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	token := b.heldOn(o, 30_000)
	refund := b.refundToday()
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, refund))
	b.settle(b.cancelledStep(o))

	r := b.receiptOf(token)
	require.Equal(t, receipt.EarmarkReleased, r.Earmark())
	require.Zero(t, r.OnAccountPaise())
	require.EqualValues(t, 30_000, r.RefundedPaise())
	refunds := b.refundsOf(o)
	require.Len(t, refunds, 1)
	rf := refunds[0]
	require.True(t, strings.HasPrefix(rf.Number(), "RFD-"))
	require.Equal(t, token, rf.ReceiptID())
	require.EqualValues(t, 30_000, rf.AmountPaise())
	require.Equal(t, payment.MethodNEFT, rf.Method())
	require.Equal(t, refund.Reference, rf.Reference())
	require.Equal(t, b.today.Format(time.DateOnly), rf.PaidOn().Format(time.DateOnly))
	require.Equal(t, creditapplication.Author{MembershipID: b.actor}, rf.Author())
	require.Empty(t, b.paymentsOf(o))
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 30_000)
}

// Review Focus 2: a token still pending when the order is cancelled (the order has not answered) is money on the order:
// the person chose refund; the settlement releases it and refunds it. The order's later answer (refused: cancelled) and
// its release find the receipt released and change nothing.
func TestSettleOrderCancellation_RefundsAPendingToken(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	token := b.tokenReceipt(o, 30_000)
	require.Equal(t, receipt.EarmarkPending, b.receiptOf(token).Earmark())
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	b.settle(b.cancelledStep(o))
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 30_000)

	b.acceptToken(o, token) // the order's answer arrives late: the receipt is no longer pending, so the order gives none
	require.Empty(t, ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid))
	require.Empty(t, ordersOutboxOf[integrationevents.OrderTokenAcceptedV1](t, b.tid))
	// a refusal answered before the cancel, delivered late: its release finds the receipt released and changes nothing
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx, command.ReleaseEarmarkCommand{
		TenantID: b.tid, OrderID: o.ID(), ReceiptID: token, Reason: receipt.ReleaseOrderNotAwaitingToken}))
	// and a refusal for the cancel, delivered after the settlement: the settlement released it already
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx, command.ReleaseEarmarkCommand{
		TenantID: b.tid, OrderID: o.ID(), ReceiptID: token, Reason: receipt.ReleaseOrderCancelled}))
	r := b.receiptOf(token)
	require.Equal(t, receipt.ReleaseOrderCancelled, r.EarmarkReason(), "the settlement's release stands")
	require.EqualValues(t, 30_000, r.RefundedPaise())
	require.Len(t, b.refundsOf(o), 1)
}

// Final money review I2: whatever order the events arrive in, a cancelled order's token money is refunded exactly once
// under refund and kept whole under keep_as_advance. The order refuses the pending token first (order_cancelled), that
// refusal is handled, delivered again, then the settlement runs, then the refusal once more: the settlement releases the
// receipt and refunds or keeps all of it, once; the refusals move nothing.
func TestSettleOrderCancellation_ATokenTheOrderRefusedFirstIsTheSettlements(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		money          order.MoneyChoice
		kept, refunded int64
	}{
		{order.MoneyRefund, 0, 30_000},
		{order.MoneyKeepAsAdvance, 30_000, 0},
	} {
		// arch-test:serial — integration: each case writes its own company's books on the shared database
		t.Run(string(tc.money), func(t *testing.T) {
			b := newMoneyBooks(t)
			o := b.newOrder(uuid.NewString())
			lead := o.CustomerLeadID().String()
			token := b.tokenReceipt(o, 30_000)
			var refund *order.RefundInstruction
			if tc.money == order.MoneyRefund {
				refund = b.refundToday()
			}
			require.NoError(t, b.cancelOrder(b.tx, o, tc.money, refund))
			before := b.creditToApply(lead)
			step := b.cancelledStep(o)

			b.acceptToken(o, token)
			refused := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
			require.Len(t, refused, 1)
			release := func() {
				t.Helper()
				require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx, command.ReleaseEarmarkCommand{
					TenantID: b.tid, OrderID: o.ID(), ReceiptID: token, Reason: receipt.ReleaseReason(refused[0].Reason)}))
			}
			release()
			release() // redelivered
			require.Equal(t, receipt.EarmarkPending, b.receiptOf(token).Earmark(), "the refusal leaves the money to the settlement")

			b.settle(step)
			b.settle(step) // redelivered
			release()      // and the refusal once more, late
			b.requireSettled(o, cancelsettlement.MoneyOf(tc.money), tc.kept, tc.refunded)
			r := b.receiptOf(token)
			require.Equal(t, receipt.EarmarkReleased, r.Earmark())
			require.Equal(t, receipt.ReleaseOrderCancelled, r.EarmarkReason())
			require.EqualValues(t, tc.refunded, r.RefundedPaise())
			require.EqualValues(t, tc.kept, r.OnAccountPaise())
			require.Len(t, b.refundsOf(o), min(1, int(tc.refunded)), "refunded once")
			require.Equal(t, before+tc.kept, b.creditToApply(lead), "kept money is the customer's credit to apply; refunded money is gone")
		})
	}
}

// F2 on real books: invoiced, the token of 30,000 applied by the invoice's money step, refund. The cancellation note
// credits the whole bill, so the invoice holds the token's 30,000 as credit (outstanding −30,000); the settlement refunds
// it as a refund payment and the invoice owes 0.
func TestSettleOrderCancellation_InvoicedOrderRefundsTheInvoiceCredit(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoicedWithAppliedToken(30_000)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	step := b.cancelledStep(o)
	require.Equal(t, order.StateInvoiced, step.PriorState)
	b.settle(step)

	notes, err := adapters.NewCreditNoteRepository(b.pool, b.tx).ListByInvoice(b.ctx, b.tid, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.Equal(t, invoicenumber.KindCancellationNote, notes[0].Kind())
	require.Equal(t, inv.GrandTotalPaise(), notes[0].AmountPaise())
	require.Equal(t, map[payment.Kind]int64{payment.KindRefund: 30_000}, b.paymentsOf(o))
	require.Zero(t, b.receivableOf(inv.ID().String()).outstanding, "the refund took the invoice's credit")
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 30_000)
}

// Final money review I1: between an invoiced order's cancel and its settlement, the cancelled order's invoice still
// owes (its cancellation note comes with the settlement), but it is no target: an apply of the customer's advance to it
// and a receipt set against it at entry are 409 order_settling on the line (re-review N2), nothing written. The settlement then
// refunds exactly the money that was on the order when the person chose (the token's 30,000), never the advance; the
// advance stays the customer's credit to apply.
func TestSettleOrderCancellation_ACancelledOrdersInvoiceTakesNoCreditBeforeTheSettlement(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoicedWithAppliedToken(30_000)
	lead := o.CustomerLeadID().String()
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	step := b.cancelledStep(o)
	owed := b.receivableOf(inv.ID().String()).outstanding
	require.Positive(t, owed, "the invoice still owes until the settlement's note")

	advance := b.recordOnAccount(lead, 50_000, b.today)
	_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceReceipt, SourceID: advance.ID().String(), Lines: []creditapplication.Line{toInvoice(inv, 50_000)}})
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.ErrorIs(t, err, creditapplication.ErrOrderSettling)
	require.Equal(t, "target_id", le.Field)
	_, err = b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		CustomerLeadID: lead, AmountPaise: 10_000, Method: string(payment.MethodNEFT), ReceivedOn: b.today,
		Applications: []creditapplication.Line{toInvoice(inv, 10_000)}})
	require.ErrorIs(t, err, creditapplication.ErrOrderSettling, "a receipt set against it at entry too")
	require.Equal(t, owed, b.receivableOf(inv.ID().String()).outstanding, "nothing applied")

	b.settle(step)
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 30_000)
	require.Equal(t, map[payment.Kind]int64{payment.KindRefund: 30_000}, b.paymentsOf(o))
	require.EqualValues(t, 50_000, b.onAccountOf(advance), "the advance stays on account")
}

// F2 (controller decision 5): a written-off part is never freed money. Invoiced, the token of 30,000 applied, 10,000
// written off: the cancel asks about 30,000; the cancellation note credits billed − credited − written off (the bill
// less 10,000), so the invoice ends at −30,000, and kept as an advance, 30,000 is the customer's credit to apply.
func TestSettleOrderCancellation_WrittenOffPartIsNotFreed(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoicedWithAppliedToken(30_000)
	lead := o.CustomerLeadID().String()
	w, err := writeoff.New(writeoff.NewInput{ID: writeoff.ID(uuid.NewString()), TenantID: b.tid, OrderID: o.ID().String(), InvoiceID: inv.ID().String(),
		NumberSeq: nextDocSeq(), AmountPaise: 10_000, Reason: "short payment on delivery", IssuedBy: b.actor, IssuedAt: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, underOrderMoneyLock(t, b.tx, b.tid, o.ID().String(), func(ctx context.Context) error {
		return adapters.NewWriteOffRepository(b.pool, b.tx).Add(ctx, w)
	}))
	facts, err := adapters.NewOrderMoney(b.pool, b.tx).GetOrderMoneyFacts(b.ctx, b.tid, o.ID().String(), "")
	require.NoError(t, err)
	freed := order.FreedMoney(facts)
	require.EqualValues(t, 30_000, freed, "the person is asked about the token, not the written-off part")
	before := b.creditToApply(lead)

	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	b.settle(b.cancelledStep(o))
	notes, err := adapters.NewCreditNoteRepository(b.pool, b.tx).ListByInvoice(b.ctx, b.tid, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1)
	require.Equal(t, inv.GrandTotalPaise()-10_000, notes[0].AmountPaise(), "billed − credited − written off")
	require.EqualValues(t, -30_000, b.receivableOf(inv.ID().String()).outstanding)
	require.Equal(t, before+30_000, b.creditToApply(lead))
	b.requireSettled(o, cancelsettlement.MoneyKeep, 30_000, 0)
}

// F18: a refund the settlement refuses (dated before the money it pays back; the cancel checked it, so the event here
// carries an earlier day than the cancel saw). Its money moves nothing (no advance refund, no payment) and the
// settlement is recorded failed / refund_dated_before_money with zero amounts and the author pair; the steps no choice
// decides still ran (the token released, on account, for the person to refund by hand). The order read's cancellation
// reads failed. A redelivery records nothing more.
func TestSettleOrderCancellation_RecordsAFailedOutcome(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	token := b.heldOn(o, 30_000)
	earlier := b.refundToday()
	earlier.RefundedOn = b.today.AddDate(0, 0, -1) // before the token's received_on
	// the cancel route refuses an earlier day, so the order is cancelled by the aggregate; the settlement reads it from the order
	b.reload(o, func(x *order.Order) error {
		return x.Cancel("customer withdrew", order.MoneyRefund, earlier, b.actor, "", nowUTC())
	})
	_ = ordersOutboxOf[integrationevents.OrderCancelledV1](t, b.tid)
	step := command.SettleOrderCancellationCommand{TenantID: b.tid, OrderID: o.ID(), By: b.actor}
	b.settle(step)

	s := b.settlementOf(o)
	require.Equal(t, cancelsettlement.Failed, s.Outcome())
	require.Equal(t, cancelsettlement.ReasonRefundDatedBeforeMoney, s.FailureReason())
	require.Equal(t, cancelsettlement.MoneyRefund, s.Money())
	require.Zero(t, s.KeptPaise())
	require.Zero(t, s.RefundedPaise())
	require.Equal(t, creditapplication.Author{MembershipID: b.actor}, s.Author())
	require.Empty(t, b.refundsOf(o), "no money moved")
	require.Empty(t, b.paymentsOf(o))
	r := b.receiptOf(token)
	require.Equal(t, receipt.EarmarkReleased, r.Earmark(), "released: on account for the person to refund by hand")
	require.EqualValues(t, 30_000, r.OnAccountPaise())

	got := b.reload(o)
	res, err := query.NewOrderCancellationHandler(adapters.NewCancelSettlementRepository(b.pool, b.tx), adapters.NewOrderMoney(b.pool, b.tx), time.Now).Handle(b.ctx,
		query.OrderCancellationQuery{TenantID: b.tid, Order: query.OrderViewOf(got)})
	require.NoError(t, err)
	require.Equal(t, &query.CancellationView{Money: "refund", Settlement: query.SettlementFailed, FailureReason: "refund_dated_before_money"},
		res.Cancellation)

	b.settle(step) // redelivered
	require.Equal(t, cancelsettlement.Failed, b.settlementOf(o).Outcome(), "one row")
	require.Empty(t, b.refundsOf(o))
}

// A redelivered order_cancelled acts once: the settlement found recorded, nothing moves twice (one transfer pair, one
// cancellation note, one settlement).
func TestSettleOrderCancellation_HandledTwiceActsOnce(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	b.heldOn(o, 30_000)
	b.clearedCheque(o, 5_000)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	step := b.cancelledStep(o)
	b.settle(step)
	b.settle(step)
	require.Equal(t, map[payment.Kind]int64{payment.KindFull: 5_000, payment.KindRefund: 5_000}, b.paymentsOf(o))
	require.Len(t, b.refundsOf(o), 1)
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 35_000)
}

// The cancellation note after an earlier credit note credits what the invoice still stands for (never past it), and a
// cancel reason the route accepted (1,000 characters, Devanagari) is clipped to the note's own limit, never refusing the
// reversal (moved from the retired compensation's unit tests).
func TestSettleOrderCancellation_NoteCreditsTheRemainderWithAClippedReason(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoicedAndOpen(uuid.NewString())
	_, err := b.mintCreditNote(b.tx).Handle(b.ctx, b.creditNoteOn(inv))
	require.NoError(t, err)
	step := command.SettleOrderCancellationCommand{TenantID: b.tid, OrderID: o.ID(), PriorState: order.StateInvoiced,
		Reason: strings.Repeat("र", order.MaxCancellationReasonChars), By: b.actor}
	b.reload(o, func(x *order.Order) error { return x.Cancel(step.Reason, "", nil, b.actor, "", nowUTC()) })
	_ = ordersOutboxOf[integrationevents.OrderCancelledV1](t, b.tid) // drained: the step is built by hand
	b.settle(step)
	notes, err := adapters.NewCreditNoteRepository(b.pool, b.tx).ListByInvoice(b.ctx, b.tid, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 2)
	require.Zero(t, creditnote.RemainingPaise(inv.GrandTotalPaise(), notes), "the invoice is fully reversed")
	reason := notes[1].Reason()
	require.Equal(t, creditnote.MaxReasonChars, utf8.RuneCountInString(reason))
	require.True(t, strings.HasPrefix(reason, "order cancelled: "))
	b.requireSettled(o, cancelsettlement.MoneyNone, 0, 0)
}

// invoicedWithAppliedToken is an order of a new customer whose held token of amount was applied to its invoice by the
// invoice's money step (the receivable open), and the invoice.
func (b moneyBooks) invoicedWithAppliedToken(amount int64) (*order.Order, *invoice.Invoice) {
	b.t.Helper()
	o := b.newOrder(uuid.NewString())
	token := b.heldOn(o, amount)
	o = b.reload(o, b.confirmed, b.packed)
	inv := b.issue(o, nowUTC(), invoice.Issuer{MembershipID: b.actor})
	require.NoError(b.t, b.openReceivable(b.tx, o, inv))
	require.Equal(b.t, receipt.EarmarkApplied, b.receiptOf(token).Earmark())
	require.Equal(b.t, inv.GrandTotalPaise()-amount, b.receivableOf(inv.ID().String()).outstanding)
	return b.reload(o), inv
}

// The order cancel and a refund on real books: an invoice whose receivable has not opened is receivable_opening (to the
// refund and the cancel alike); once it
// is overpaid by 2,000 a refund of 2,001 is exceeds_credit and 2,000 goes through.
func TestRefund_CappedOnRealBooks(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoiced(uuid.NewString())
	refund := func(amount int64) error {
		_, err := command.NewRecordPaymentHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
			adapters.NewOrderMoney(b.pool, b.tx), time.Now, adapters.NewPolicyReplicaRepository(b.pool, b.tx), b.newPayID).Handle(b.ctx, command.RecordPaymentCommand{TenantID: b.tid, OrderID: o.ID(),
			Kind: string(payment.KindRefund), Method: string(payment.MethodNEFT), AmountPaise: amount, RecordedByMembership: b.actor})
		return err
	}
	require.ErrorIs(t, refund(1), receivable.ErrOpening, "F4: the receivable is still opening")
	require.ErrorIs(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil), receivable.ErrOpening, "M4: the cancel waits for it too")
	require.Equal(t, order.StateInvoiced, b.reload(o).State())
	require.NoError(t, b.openReceivable(b.tx, o, inv))
	b.clearedCheque(o, inv.GrandTotalPaise()-tokenPaise+2_000) // what it owes after its held token, and 2,000 more
	require.ErrorIs(t, refund(2_001), creditapplication.ErrExceedsCredit)
	require.NoError(t, refund(2_000))
	require.Zero(t, b.receivableOf(inv.ID().String()).outstanding)
}

// payReference takes a reference by another payment, as production can: on a new order of a new customer, a cheque of
// amount clears, then a refund of it by reference goes through the refund's command (its customer's money lock, within
// its cap).
func (b moneyBooks) payReference(reference string, amount int64) {
	b.t.Helper()
	other := b.newOrder(uuid.NewString())
	b.clearedCheque(other, amount)
	_, err := command.NewRecordPaymentHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
		adapters.NewOrderMoney(b.pool, b.tx), time.Now, adapters.NewPolicyReplicaRepository(b.pool, b.tx), b.newPayID).Handle(b.ctx, command.RecordPaymentCommand{TenantID: b.tid, OrderID: other.ID(),
		Kind: string(payment.KindRefund), Method: string(payment.MethodNEFT), AmountPaise: amount, ExternalReference: reference, RecordedByMembership: b.actor})
	require.NoError(b.t, err)
}

// Ruling C2 on real books. The cancel reads the refund's reference before any lock: one another payment has already is
// refused (payment_duplicate_reference) and nothing is cancelled. The race: an order never invoiced, paid 5,000 by a
// cleared cheque, is cancelled with a refund whose reference is free; before its settlement runs, another payment takes
// the reference. The settlement's refund payment meets uq_orders_payments_external_reference, its transaction rolls
// back, and the outcome is recorded failed (refund_duplicate_reference, zeros) in a fresh one, never a retry: the cheque
// money stays on the order for the person to refund by hand. A redelivery records nothing more.
func TestSettleOrderCancellation_ARefundReferenceTakenMeanwhileIsAFailedOutcome(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	money := adapters.NewOrderMoney(b.pool, b.tx)
	refund := b.refundToday()

	taken := b.refundToday()
	b.payReference(taken.Reference, 1_000)
	refused := b.newOrder(uuid.NewString())
	b.clearedCheque(refused, 5_000)
	require.ErrorIs(t, b.cancelOrder(b.tx, refused, order.MoneyRefund, taken), payment.ErrAlreadyExistsForExternalReference)
	require.Equal(t, order.StateQuotationApproved, b.reload(refused).State(), "the refused cancel cancels nothing")

	o := b.newOrder(uuid.NewString())
	b.clearedCheque(o, 5_000)
	takenBefore, err := money.PaymentReferenceTaken(b.ctx, b.tid, refund.Reference)
	require.NoError(t, err)
	require.False(t, takenBefore)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, refund))
	b.payReference(refund.Reference, 1_000) // committed between the cancel and its settlement
	takenNow, err := money.PaymentReferenceTaken(b.ctx, b.tid, refund.Reference)
	require.NoError(t, err)
	require.True(t, takenNow)
	step := b.cancelledStep(o)
	b.settle(step)

	s := b.settlementOf(o)
	require.Equal(t, cancelsettlement.Failed, s.Outcome())
	require.Equal(t, cancelsettlement.ReasonRefundDuplicateReference, s.FailureReason())
	require.Zero(t, s.KeptPaise())
	require.Zero(t, s.RefundedPaise())
	require.Equal(t, map[payment.Kind]int64{payment.KindFull: 5_000}, b.paymentsOf(o), "no refund payment: the money stays on the order")
	b.settle(step) // redelivered
	require.Equal(t, cancelsettlement.ReasonRefundDuplicateReference, b.settlementOf(o).FailureReason(), "one row")
	require.Equal(t, map[payment.Kind]int64{payment.KindFull: 5_000}, b.paymentsOf(o))
}

// C1 / M1 on an invoiced order: a failed settlement still runs the steps no choice decides. Invoiced, the token of 30,000
// applied, refund; the event carries a day before the token was applied, so the refund is refused. The cancellation note
// stands (the whole bill), the invoice holds the token's 30,000 as credit (outstanding −30,000), the settlement is failed
// refund_dated_before_money with zeros and no refund payment, and the credit is the person's to refund by hand.
func TestSettleOrderCancellation_AnInvoicedOrdersFailedOutcomeKeepsItsNote(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoicedWithAppliedToken(30_000)
	facts, err := adapters.NewOrderMoney(b.pool, b.tx).GetOrderMoneyFacts(b.ctx, b.tid, o.ID().String(), "")
	require.NoError(t, err)
	earlier := b.refundToday()
	earlier.RefundedOn = facts.NewestAppliedOn.AddDate(0, 0, -1) // before the token was applied to the bill
	// the cancel route refuses an earlier day, so the order is cancelled by the aggregate; the settlement reads it from the order
	b.reload(o, func(x *order.Order) error {
		return x.Cancel("customer withdrew", order.MoneyRefund, earlier, b.actor, "", nowUTC())
	})
	_ = ordersOutboxOf[integrationevents.OrderCancelledV1](t, b.tid)
	step := command.SettleOrderCancellationCommand{TenantID: b.tid, OrderID: o.ID(), By: b.actor}
	b.settle(step)

	s := b.settlementOf(o)
	require.Equal(t, cancelsettlement.Failed, s.Outcome())
	require.Equal(t, cancelsettlement.ReasonRefundDatedBeforeMoney, s.FailureReason())
	require.Zero(t, s.RefundedPaise())
	notes, err := adapters.NewCreditNoteRepository(b.pool, b.tx).ListByInvoice(b.ctx, b.tid, inv.ID())
	require.NoError(t, err)
	require.Len(t, notes, 1, "the cancellation note stands")
	require.Equal(t, invoicenumber.KindCancellationNote, notes[0].Kind())
	require.Equal(t, inv.GrandTotalPaise(), notes[0].AmountPaise())
	require.EqualValues(t, -30_000, b.receivableOf(inv.ID().String()).outstanding, "the token's money is the invoice's credit")
	require.Empty(t, b.paymentsOf(o), "the choice moved no money")

	_, err = command.NewRecordPaymentHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
		adapters.NewOrderMoney(b.pool, b.tx), time.Now, adapters.NewPolicyReplicaRepository(b.pool, b.tx), b.newPayID).Handle(b.ctx, command.RecordPaymentCommand{TenantID: b.tid, OrderID: o.ID(),
		Kind: string(payment.KindRefund), Method: string(payment.MethodNEFT), AmountPaise: 30_000, RecordedByMembership: b.actor})
	require.NoError(t, err, "refunded by hand")
	require.Zero(t, b.receivableOf(inv.ID().String()).outstanding)
}

// bounceCleared records the bank's late return of a cleared cheque (a bounce after clearance), with no customer charge:
// its cheque_return payments land on the orders it paid, as the bank's fact.
func (b moneyBooks) bounceCleared(id cheque.ID) {
	b.t.Helper()
	zero := int64(0)
	require.NoError(b.t, command.NewBounceChequeHandler(b.tx, b.accounts(), adapters.NewChequeRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
		adapters.NewOrderRepository(b.pool, b.tx), adapters.NewOutboxEnqueuer(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, b.newPayID).Handle(b.ctx,
		command.BounceChequeCommand{TenantID: b.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, CustomerChargePaise: &zero, By: b.actor}))
}

// cancellationOf is the order read's cancellation, as the route answers it.
func (b moneyBooks) cancellationOf(o *order.Order) *query.CancellationView {
	b.t.Helper()
	res, err := query.NewOrderCancellationHandler(adapters.NewCancelSettlementRepository(b.pool, b.tx), adapters.NewOrderMoney(b.pool, b.tx), time.Now).Handle(b.ctx,
		query.OrderCancellationQuery{TenantID: b.tid, Order: query.OrderViewOf(b.reload(o))})
	require.NoError(b.t, err)
	require.NotNil(b.t, res.Cancellation)
	return res.Cancellation
}

// Owner ruling (the late bounce): a cleared cheque bounces after its order was cancelled and settled. The bank's return
// is written as always (a cheque_return on the order) and the settlement is not undone; the order read shows what came
// back after it. Kept as an advance by the transfer pair, the read names the transfer's receipt, the advance the return
// left unfunded, so the person can cancel it.
func TestSettleOrderCancellation_AChequeReturnedAfterAKeepIsShownWithItsTransfer(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	id := b.clearedCheque(o, 5_000)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	b.settle(b.cancelledStep(o))
	b.requireSettled(o, cancelsettlement.MoneyKeep, 5_000, 0)
	require.Empty(t, b.cancellationOf(o).ReturnedAfterSettlementPaise, "nothing came back yet")
	var transfer string
	for _, e := range ordersOutboxOf[integrationevents.ReceiptRecordedV2](t, b.tid) {
		if e.FromOrderID == o.ID().String() {
			transfer = e.ReceiptID
		}
	}
	require.NotEmpty(t, transfer)
	undo := command.CancelReceiptCommand{TenantID: b.tid, By: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		ReceiptID: receipt.ID(transfer), Reason: "the cheque came back", CanRefund: true}
	require.ErrorIs(t, b.cancelReceipt(b.tx).Handle(b.ctx, undo), receipt.ErrTransferNotReturned,
		"nothing came back: the cancel would take the advance away while the transfer_out stands")

	b.bounceCleared(id)
	require.Equal(t, map[payment.Kind]int64{payment.KindFull: 5_000, payment.KindTransferOut: 5_000, payment.KindChequeReturn: 5_000}, b.paymentsOf(o),
		"the bank's return is written")
	b.requireSettled(o, cancelsettlement.MoneyKeep, 5_000, 0) // never undone by itself
	got := b.cancellationOf(o)
	require.EqualValues(t, 5_000, got.ReturnedAfterSettlementPaise)
	require.Equal(t, transfer, got.TransferReceiptID)

	require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, undo), "the person undoes the transfer the return left unfunded")
	require.Empty(t, b.cancellationOf(o).TransferReceiptID, "no transfer stands")
}

// The late bounce after a refund settlement: the return is shown; no receipt is named (the refund kept no advance).
func TestSettleOrderCancellation_AChequeReturnedAfterARefundIsShown(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	id := b.clearedCheque(o, 5_000)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	b.settle(b.cancelledStep(o))
	b.bounceCleared(id)
	got := b.cancellationOf(o)
	require.EqualValues(t, 5_000, got.ReturnedAfterSettlementPaise)
	require.Empty(t, got.TransferReceiptID)
}

// A bounce before the settlement runs is money the settlement already saw (the order nets to zero, nothing to keep):
// the read shows nothing returned after it.
func TestSettleOrderCancellation_AChequeReturnedBeforeTheSettlementIsNotShown(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	id := b.clearedCheque(o, 5_000)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	b.bounceCleared(id)
	require.Zero(t, b.cancellationOf(o).ReturnedAfterSettlementPaise, "pending: nothing after a settlement")
	b.settle(b.cancelledStep(o))
	b.requireSettled(o, cancelsettlement.MoneyKeep, 0, 0)
	got := b.cancellationOf(o)
	require.Zero(t, got.ReturnedAfterSettlementPaise)
	require.Empty(t, got.TransferReceiptID)
}

// Re-review N1: a token the order refused for another reason (token_already_recorded) before the cancel, its release
// delivered after the cancel, is still money the cancel counted: the release leaves it to the settlement, which refunds
// or keeps exactly what the person was shown (both tokens), whatever order the release and the settlement run in.
func TestSettleOrderCancellation_ATokenRefusedBeforeTheCancelIsTheSettlements(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		money          order.MoneyChoice
		kept, refunded int64
	}{
		{order.MoneyRefund, 0, 50_000},
		{order.MoneyKeepAsAdvance, 50_000, 0},
	} {
		// arch-test:serial — integration: each case writes its own company's books on the shared database
		t.Run(string(tc.money), func(t *testing.T) {
			b := newMoneyBooks(t)
			o := b.newOrder(uuid.NewString())
			lead := o.CustomerLeadID().String()
			first := b.tokenReceipt(o, 30_000)
			second := b.tokenReceipt(o, 20_000) // recorded while the order still waited for its token
			b.acceptToken(o, first)
			b.holdToken(o, first)
			_ = ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
			b.acceptToken(o, second)
			refused := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
			require.Len(t, refused, 1)
			require.NotEqual(t, string(receipt.ReleaseOrderCancelled), refused[0].Reason, "refused for another reason, before the cancel")

			var refund *order.RefundInstruction
			if tc.money == order.MoneyRefund {
				refund = b.refundToday()
			}
			require.NoError(t, b.cancelOrder(b.tx, o, tc.money, refund))
			before := b.creditToApply(lead)
			// the refusal's release is delivered after the cancel: the order is cancelled, so it moves nothing
			require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx,
				command.ReleaseEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: second, Reason: receipt.ReleaseReason(refused[0].Reason)}))
			require.Equal(t, receipt.EarmarkPending, b.receiptOf(second).Earmark(), "left to the settlement")

			b.settle(b.cancelledStep(o))
			b.requireSettled(o, cancelsettlement.MoneyOf(tc.money), tc.kept, tc.refunded)
			r := b.receiptOf(second)
			require.Equal(t, receipt.EarmarkReleased, r.Earmark())
			require.Equal(t, receipt.ReleaseOrderCancelled, r.EarmarkReason())
			require.Equal(t, before+tc.kept, b.creditToApply(lead))
		})
	}
}

// Re-review N4: the settlement is replay-safe. order_cancelled delivered again, as the dead-letter replay does hours
// later, finds the order's one settlement (its key) under P and moves nothing: one refund, one settlement, the same
// settled_at, the customer's credit unchanged.
func TestSettleOrderCancellation_ARedeliveredCancelSettlesOnce(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	lead := o.CustomerLeadID().String()
	b.heldOn(o, 30_000)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	step := b.cancelledStep(o)
	b.settle(step)
	first := b.settlementOf(o)
	credit := b.creditToApply(lead)

	for range 3 {
		require.NoError(t, b.settler(b.tx).Handle(b.ctx, step)) // a fresh delivery, as the replay job sends it
	}
	again := b.settlementOf(o)
	require.Equal(t, first.SettledAt(), again.SettledAt(), "one settlement")
	b.requireSettled(o, cancelsettlement.MoneyRefund, 0, 30_000)
	require.Len(t, b.refundsOf(o), 1, "refunded once")
	require.Equal(t, credit, b.creditToApply(lead))
}

// Re-review N2: from the cancel until its settlement is recorded, the cancelled order's invoice is frozen. An
// application into it (a receipt applied before the cancel) is not reversed, nor is it undone by cancelling that
// receipt; the invoice is no source; each is 409 order_settling and writes nothing. The settlement then keeps exactly
// what the cancel showed, and afterwards the normal rules apply: the application is reversed, and the invoice's credit
// is a source.
func TestSettleOrderCancellation_AnInvoiceIsFrozenUntilItsSettlement(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o, inv := b.invoicedWithAppliedToken(30_000)
	lead := o.CustomerLeadID().String()
	paid := b.recordOnAccount(lead, 5_000, b.today)
	_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceReceipt, SourceID: paid.ID().String(), Lines: []creditapplication.Line{toInvoice(inv, 5_000)}})
	require.NoError(t, err)
	into := b.onlyLiveApplication(paid.ID())
	_, other := b.invoicedAndOpen(lead)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	step := b.cancelledStep(o)
	owed := b.receivableOf(inv.ID().String()).outstanding

	reverse := func() error {
		_, err := b.reverseApplication(b.tx).Handle(b.ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
			Author: creditapplication.Author{MembershipID: b.actor}, ApplicationID: into.ID(), Reason: "applied to the wrong invoice"})
		return err
	}
	useAsSource := func() error {
		_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
			PartyID: lead, SourceKind: creditapplication.SourceInvoice, SourceID: inv.ID().String(), Lines: []creditapplication.Line{toInvoice(other, 1_000)}})
		return err
	}
	require.ErrorIs(t, reverse(), creditapplication.ErrOrderSettling, "an application into it")
	require.ErrorIs(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: paid.ID(), Reason: "entered by mistake"}),
		creditapplication.ErrOrderSettling, "the receipt applied to it")
	require.ErrorIs(t, useAsSource(), creditapplication.ErrOrderSettling, "as a source")
	require.Equal(t, owed, b.receivableOf(inv.ID().String()).outstanding, "nothing moved")
	require.Zero(t, b.reversalsOf(into))
	require.False(t, b.receiptOf(paid.ID()).IsCancelled())

	b.settle(step)
	b.requireSettled(o, cancelsettlement.MoneyKeep, 35_000, 0)
	require.EqualValues(t, -35_000, b.receivableOf(inv.ID().String()).outstanding, "the kept money is the invoice's credit")
	require.NoError(t, useAsSource(), "a source once settled")
	require.NoError(t, reverse(), "reversed once settled")
	require.Equal(t, 1, b.reversalsOf(into))
}

// Re-review 2 M1: the freeze holds for an application OUT of the frozen invoice too. An invoice in credit is the source
// of an application into another order's invoice; its order is cancelled after; until the settlement the application is
// not reversed (409 order_settling) and nothing moves, and once settled it is.
func TestSettleOrderCancellation_AnApplicationOutOfAFrozenInvoiceIsNotReversed(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	b.clearedCheque(o, b.receivableOf(inv.ID().String()).outstanding+2_000) // the invoice is 2,000 in credit
	_, other := b.invoicedAndOpen(lead)
	_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceInvoice, SourceID: inv.ID().String(), Lines: []creditapplication.Line{toInvoice(other, 1_000)}})
	require.NoError(t, err)
	live, err := b.applications().ListLiveBySource(b.ctx, b.tid, inv.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	out := live[0]
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	owedBy := b.receivableOf(other.ID().String()).outstanding
	creditOf := b.receivableOf(inv.ID().String()).outstanding

	reverse := func() error {
		_, err := b.reverseApplication(b.tx).Handle(b.ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
			Author: creditapplication.Author{MembershipID: b.actor}, ApplicationID: out.ID(), Reason: "applied by mistake"})
		return err
	}
	require.ErrorIs(t, reverse(), creditapplication.ErrOrderSettling, "an application out of it")
	require.Zero(t, b.reversalsOf(out))
	require.Equal(t, owedBy, b.receivableOf(other.ID().String()).outstanding, "nothing moved")
	require.Equal(t, creditOf, b.receivableOf(inv.ID().String()).outstanding, "nothing moved")

	b.settle(b.cancelledStep(o))
	require.NoError(t, reverse(), "reversed once settled")
	require.Equal(t, 1, b.reversalsOf(out))
}

// Re-review N3: "no target" ends with the settlement. An invoiced order paid by a cheque is cancelled with a refund and
// settled; the cheque then bounces (the bank's late return), so the invoice owes again; money the customer pays to cover
// it is applied to that invoice.
func TestSettleOrderCancellation_AnInvoiceOwingAgainAfterItsSettlementIsATarget(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	id := b.clearedCheque(o, inv.GrandTotalPaise())
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyRefund, b.refundToday()))
	b.settle(b.cancelledStep(o))
	require.Equal(t, cancelsettlement.Settled, b.settlementOf(o).Outcome())
	require.Positive(t, b.settlementOf(o).RefundedPaise(), "the invoice credit (the cheque) and the token refunded")
	require.Zero(t, b.receivableOf(inv.ID().String()).outstanding)

	b.bounceCleared(id)
	owed := b.receivableOf(inv.ID().String()).outstanding
	require.Positive(t, owed, "the bounce leaves the invoice owing")
	cover := b.recordOnAccount(lead, owed, b.today)
	_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceReceipt, SourceID: cover.ID().String(), Lines: []creditapplication.Line{toInvoice(inv, owed)}})
	require.NoError(t, err)
	require.Zero(t, b.receivableOf(inv.ID().String()).outstanding)
}

// Re-review 2 M2: the release's read of the order (N1) takes no row lock. While another transaction holds the order's
// row (as a cancel does until it commits), the release still completes at once, under the customer's money lock alone.
func TestReleaseEarmark_ReadsTheOrderWithoutItsRowLock(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	first := b.tokenReceipt(o, 30_000)
	second := b.tokenReceipt(o, 20_000)
	b.acceptToken(o, first)
	b.holdToken(o, first)
	_ = ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	b.acceptToken(o, second)
	refused := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	require.Len(t, refused, 1)

	owner, err := pgx.Connect(b.ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(b.ctx)) })
	holder, err := owner.Begin(b.ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(b.ctx)) })
	_, err = holder.Exec(b.ctx, `SELECT 1 FROM orders.orders WHERE id = $1 FOR UPDATE`, o.ID().String())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(b.ctx, 3*time.Second)
	defer cancel()
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(ctx,
		command.ReleaseEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: second, Reason: receipt.ReleaseReason(refused[0].Reason)}),
		"the release waited for the order's row")
	require.Equal(t, receipt.EarmarkReleased, b.receiptOf(second).Earmark())
}

// AC3b item 6: the invoice and credit reads say `settling` where the writes answer order_settling, from one predicate
// (orders.order_settling): the invoice of a cancelled order with no settlement yet, as a bill (the receivables list and
// the single read) and as a credit source (the customer's credits); false for another order's invoice, and false again
// once the settlement is recorded.
func TestSettleOrderCancellation_TheReadsSayWhatTheWritesRefuse(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAndOpen(lead)
	b.clearedCheque(o, b.receivableOf(inv.ID().String()).outstanding+2_000) // 2,000 in credit
	_, other := b.invoicedAndOpen(lead)
	store, credits := adapters.NewReceivableStore(b.pool, b.tx), adapters.NewCreditReader(b.pool, b.tx)
	settling := func() (invoice, otherInvoice bool, source bool) {
		b.t.Helper()
		one, err := store.Get(b.ctx, b.tid, inv.ID().String())
		require.NoError(b.t, err)
		two, err := store.Get(b.ctx, b.tid, other.ID().String())
		require.NoError(b.t, err)
		listed, err := store.ListOpen(b.ctx, b.tid, query.ReceivableFilter{CustomerLeadID: lead}, pagination.Cursor{}, 50)
		require.NoError(b.t, err)
		for _, r := range listed {
			require.Equal(b.t, r.InvoiceID == other.ID().String() && two.Settling, r.Settling && r.InvoiceID == other.ID().String(), "the list row agrees with the single read")
		}
		got, err := credits.CustomerCredits(b.ctx, b.tid, lead)
		require.NoError(b.t, err)
		for _, c := range got {
			if c.SourceID == inv.ID().String() {
				source = c.Settling
			} else {
				require.False(b.t, c.Settling, "a credit that is no cancelled order's invoice")
			}
		}
		return one.Settling, two.Settling, source
	}
	a, c, s := settling()
	require.False(t, a || c || s, "nothing cancelled")

	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil))
	a, c, s = settling()
	require.True(t, a, "the bill of the cancelled order")
	require.False(t, c, "another order's bill")
	require.True(t, s, "its credit as a source")

	b.settle(b.cancelledStep(o))
	a, c, s = settling()
	require.False(t, a || c || s, "settled: the normal rules apply again")
}

// AC3b B: the cancel keeps its request on the order, in the cancel's own transaction: where it was cancelled from, the
// refund instruction, who cancelled (the author pair) and the stall clock all round trip, and a retry restarts only the clock.
func TestOrderRepo_TheCancelKeepsItsRequest(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	person := uuid.NewString()
	refund := b.refundToday()
	b.reload(o, func(x *order.Order) error {
		return x.Cancel("customer withdrew", order.MoneyRefund, refund, b.actor, person, nowUTC())
	})
	got := b.reload(o)
	req, ok := got.CancelRequest()
	require.True(t, ok)
	require.Equal(t, order.StateQuotationApproved, req.PriorState)
	require.Equal(t, refund, req.Refund)
	require.Equal(t, b.actor, req.By)
	require.Equal(t, person, req.OperatorPersonID)
	require.Equal(t, order.MoneyRefund, got.CancelMoney())

	later := nowUTC().Add(time.Hour)
	again := b.reload(o, func(x *order.Order) error { return x.ResendCancellation(later) })
	again = b.reload(again)
	req2, _ := again.CancelRequest()
	require.WithinDuration(t, later, req2.RequestedAt, time.Millisecond)
	req2.RequestedAt = req.RequestedAt
	require.Equal(t, req, req2, "a retry moves the clock and nothing else")

	plain := b.reload(b.newOrder(uuid.NewString()))
	_, ok = plain.CancelRequest()
	require.False(t, ok)
}
