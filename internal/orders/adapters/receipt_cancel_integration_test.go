//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; RequireQueued bounds every wait, and each holder is released.
// arch-test:raw-sql-justified — the plan gate seeds the order money tables in bulk (no typed helper writes 30,000 rows a table
// beside a 5,000-company tail) and plans the shipped statements over them.
// arch-test:sql-contract — undoing an application, cancelling a receipt (and its order's step), refunding an advance
// and undoing a refund on real Postgres under the customer's money lock (and the order's, for the order's step): each
// write commits or rolls back whole, two writers of one receipt's money queue, a reversal is written once, the order's
// step is recorded once, and the money a cancel frees is read in one statement.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func (b moneyBooks) reverseApplication(uow pg.UnitOfWork) command.ReverseCreditApplicationHandler {
	return command.NewReverseCreditApplicationHandler(uow, b.accounts(), b.applications(), adapters.NewCreditBalances(b.pool, b.tx), b.receipts(), adapters.NewPolicyReplicaRepository(b.pool, b.tx),
		time.Now, newApplicationID)
}

func (b moneyBooks) cancelReceipt(uow pg.UnitOfWork) command.CancelReceiptHandler {
	return command.NewCancelReceiptHandler(uow, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), b.applications(), adapters.NewCreditBalances(b.pool, b.tx),
		adapters.NewOrderMoney(b.pool, b.tx), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, newApplicationID)
}

func (b moneyBooks) applyReceiptCancel(uow pg.UnitOfWork) command.ApplyReceiptCancelHandler {
	return command.NewApplyReceiptCancelHandler(uow, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewReceiptOrderEffectRepository(b.pool, b.tx),
		b.accounts(), adapters.NewOrderMoney(b.pool, b.tx), time.Now, uuid.NewString)
}

func (b moneyBooks) refunds() *adapters.AdvanceRefundRepository {
	return adapters.NewAdvanceRefundRepository(b.pool, b.tx)
}

func (b moneyBooks) refundAdvance(uow pg.UnitOfWork) command.RefundAdvanceHandler {
	return command.NewRefundAdvanceHandler(uow, b.accounts(), b.receipts(), b.refunds(), adapters.NewDocumentNumberAllocator(b.pool),
		adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) })
}

func (b moneyBooks) reverseRefund(uow pg.UnitOfWork) command.ReverseAdvanceRefundHandler {
	return command.NewReverseAdvanceRefundHandler(uow, b.accounts(), b.receipts(), b.refunds(), adapters.NewPolicyReplicaRepository(b.pool, b.tx),
		time.Now, func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) })
}

// receiptWith records a receipt of the customer of amount with applied set against inv (none when 0), and returns it.
func (b moneyBooks) receiptWith(lead string, amount int64, inv *invoice.Invoice, applied int64) receipt.ID {
	b.t.Helper()
	cmd := command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, Author: creditapplication.Author{MembershipID: b.actor}, CustomerLeadID: lead,
		AmountPaise: amount, Method: string(payment.MethodUPI)}
	if applied > 0 {
		cmd.Applications = []creditapplication.Line{toInvoice(inv, applied)}
	}
	res, err := b.recordReceipt().Handle(b.ctx, cmd)
	require.NoError(b.t, err)
	return res.ReceiptID
}

// onlyLiveApplication is the receipt's one standing application.
func (b moneyBooks) onlyLiveApplication(id receipt.ID) *creditapplication.Application {
	b.t.Helper()
	live, err := b.applications().ListLiveBySource(b.ctx, b.tid, id.String())
	require.NoError(b.t, err)
	require.Len(b.t, live, 1)
	return live[0]
}

// reversalsOf counts the reversals of the application (the unique key allows one).
func (b moneyBooks) reversalsOf(a *creditapplication.Application) int {
	b.t.Helper()
	got, err := b.applications().GetByID(b.ctx, b.tid, a.ID())
	require.NoError(b.t, err)
	if got.ReversedByID() == "" {
		return 0
	}
	return 1
}

// Two reversals of one application race: the second queues on the customer's money lock, reads the application under it
// (F7) and is refused already_reversed; one reversal stands, and the receipt got its money back once. Both ways round.
func TestReverseCreditApplication_RacingReversalsWriteOne(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	owed := b.receivableOf(inv.ID().String()).outstanding
	id := b.receiptWith(lead, 10_000, inv, 6_000)
	app := b.onlyLiveApplication(id)
	reverse := func(uow pg.UnitOfWork) error {
		_, err := b.reverseApplication(uow).Handle(b.ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
			Author: creditapplication.Author{MembershipID: b.actor}, ApplicationID: app.ID(), Reason: "wrong bill"})
		return err
	}

	queued, errFirst, errSecond := pair(t, b, advisoryWait, reverse, func() error { return reverse(b.tx) })
	require.False(t, pg.IsDeadlock(errFirst))
	require.False(t, pg.IsDeadlock(errSecond))
	require.NoError(t, queued, "the second reversal queues behind the first on the customer's money lock")
	require.NoError(t, errFirst)
	require.ErrorIs(t, errSecond, creditapplication.ErrAlreadyReversed)
	require.Equal(t, 1, b.reversalsOf(app))
	require.EqualValues(t, 10_000, b.onAccountOf(b.receiptOf(id)), "the money came back once")
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, outstanding: owed}, b.receivableOf(inv.ID().String()), "the invoice owes again all but its held token")
	require.Len(t, ordersOutboxOf[integrationevents.CreditApplicationReversedV1](t, b.tid), 1)
}

// Two reversals of one advance refund race: the second queues, then is already_reversed; one reversal row, the receipt's
// money back on account once.
func TestReverseAdvanceRefund_RacingReversalsWriteOne(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	id := b.receiptWith(lead, 4_000, nil, 0)
	res, err := b.refundAdvance(b.tx).Handle(b.ctx, command.RefundAdvanceCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		ReceiptID: id, AmountPaise: 2_500, Method: string(payment.MethodNEFT)})
	require.NoError(t, err)
	reverse := func(uow pg.UnitOfWork) error {
		_, err := b.reverseRefund(uow).Handle(b.ctx, command.ReverseAdvanceRefundCommand{TenantID: b.tid,
			Author: creditapplication.Author{MembershipID: b.actor}, AdvanceRefundID: res.RefundID, Reason: "paid twice"})
		return err
	}

	queued, errFirst, errSecond := pair(t, b, advisoryWait, reverse, func() error { return reverse(b.tx) })
	require.False(t, pg.IsDeadlock(errFirst))
	require.False(t, pg.IsDeadlock(errSecond))
	require.NoError(t, queued)
	require.NoError(t, errFirst)
	require.ErrorIs(t, errSecond, advancerefund.ErrAlreadyReversed)
	rows, err := b.refunds().ListByReceipt(b.ctx, b.tid, id)
	require.NoError(t, err)
	require.Len(t, rows, 2, "the refund and one reversal")
	got := b.receiptOf(id)
	require.EqualValues(t, 4_000, got.OnAccountPaise())
	require.Zero(t, got.RefundedPaise())
}

// A receipt's cancel and a reversal of its application race (both ways round), and queue on the customer's money lock:
// whichever is second reads what the first left. The cancel first: the reversal finds the application reversed. The
// reversal first: the cancel finds no live application and cancels. One reversal row either way, never 40P01.
func TestMoneyLock_ReceiptCancelAndReversalOfItsApplicationQueue(t *testing.T) {
	for _, cancelFirst := range []bool{true, false} {
		name := map[bool]string{true: "the cancel first", false: "the reversal first"}[cancelFirst]
		// arch-test:serial — integration: each pair holds the customer's money lock on the shared database
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			_, inv := b.invoicedAndOpen(lead)
			id := b.receiptWith(lead, 10_000, inv, 6_000)
			app := b.onlyLiveApplication(id)
			cancel := func(uow pg.UnitOfWork) error {
				return b.cancelReceipt(uow).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
					Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: id, Reason: "entered twice"})
			}
			reverse := func(uow pg.UnitOfWork) error {
				_, err := b.reverseApplication(uow).Handle(b.ctx, command.ReverseCreditApplicationCommand{TenantID: b.tid,
					Author: creditapplication.Author{MembershipID: b.actor}, ApplicationID: app.ID(), Reason: "wrong bill"})
				return err
			}
			first, second := cancel, reverse
			if !cancelFirst {
				first, second = reverse, cancel
			}
			queued, errFirst, errSecond := pair(t, b, advisoryWait, first, func() error { return second(b.tx) })
			require.False(t, pg.IsDeadlock(errFirst), "40P01: %v", errFirst)
			require.False(t, pg.IsDeadlock(errSecond), "40P01: %v", errSecond)
			require.NoError(t, queued)
			require.NoError(t, errFirst)
			if cancelFirst {
				require.ErrorIs(t, errSecond, creditapplication.ErrAlreadyReversed)
			} else {
				require.NoError(t, errSecond)
			}
			require.Equal(t, 1, b.reversalsOf(app))
			got := b.receiptOf(id)
			require.True(t, got.IsCancelled())
			require.EqualValues(t, 10_000, got.OnAccountPaise())
		})
	}
}

// One receipt with 5,000 on account: a refund of 5,000 and an application of 5,000 race, both ways round. They queue on
// the customer's money lock; the second is exceeds_credit and writes nothing.
func TestRefundAdvance_RacesAnApplicationOfOneReceipt(t *testing.T) {
	for _, refundFirst := range []bool{true, false} {
		name := map[bool]string{true: "the refund first", false: "the application first"}[refundFirst]
		// arch-test:serial — integration: each pair holds the customer's money lock on the shared database
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			_, inv := b.invoicedAndOpen(lead)
			id := b.receiptWith(lead, 5_000, nil, 0)
			refund := func(uow pg.UnitOfWork) error {
				_, err := b.refundAdvance(uow).Handle(b.ctx, command.RefundAdvanceCommand{TenantID: b.tid,
					Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: id, AmountPaise: 5_000, Method: string(payment.MethodNEFT)})
				return err
			}
			apply := func(uow pg.UnitOfWork) error {
				_, err := b.applyCredit(uow).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
					PartyID: lead, SourceKind: creditapplication.SourceReceipt, SourceID: id.String(), Lines: []creditapplication.Line{toInvoice(inv, 5_000)}})
				return err
			}
			first, second := refund, apply
			if !refundFirst {
				first, second = apply, refund
			}
			queued, errFirst, errSecond := pair(t, b, advisoryWait, first, func() error { return second(b.tx) })
			require.False(t, pg.IsDeadlock(errFirst))
			require.False(t, pg.IsDeadlock(errSecond))
			require.NoError(t, queued)
			require.NoError(t, errFirst)
			require.ErrorIs(t, errSecond, creditapplication.ErrExceedsCredit)
			got := b.receiptOf(id)
			require.Zero(t, got.OnAccountPaise())
			refunds, err := b.refunds().ListByReceipt(b.ctx, b.tid, id)
			require.NoError(t, err)
			live, err := b.applications().ListLiveBySource(b.ctx, b.tid, id.String())
			require.NoError(t, err)
			require.Equal(t, 1, len(refunds)+len(live), "one of them landed")
			require.Equal(t, refundFirst, len(refunds) == 1)
		})
	}
}

func (b moneyBooks) receiptOf(id receipt.ID) *receipt.Receipt {
	b.t.Helper()
	got, err := b.receipts().GetByID(b.ctx, b.tid, id)
	require.NoError(b.t, err)
	return got
}

// The order money read on real books (F2, F4): an order invoiced with a token applied frees what the bill took in; an
// order invoiced whose receivable has not opened yet frees its cleared cheque and its held token; the receipt being
// cancelled is left out when asked; the cheques allocated to it still in hand are listed, a cleared one is not.
func TestMoneyOnOrder_MeasuresTheMoneyTheCancelFreesOnRealBooks(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	money := adapters.NewOrderMoney(b.pool, b.tx)
	freed := func(orderID string) (int64, error) {
		f, err := money.GetOrderMoneyFacts(b.ctx, b.tid, orderID, "")
		return order.FreedMoney(f), err
	}

	// invoiced, a token of 3,000 applied by the invoice's money step: the bill took 3,000 in
	o := b.newOrder(lead)
	token := b.tokenReceipt(o, 3_000)
	b.acceptToken(o, token)
	b.holdToken(o, token)
	o = b.reload(o, b.confirmed, b.packed)
	inv := b.issue(o, nowUTC(), invoice.Issuer{MembershipID: b.actor})
	facts, err := money.GetOrderMoneyFacts(b.ctx, b.tid, o.ID().String(), "")
	require.NoError(t, err)
	require.True(t, facts.Invoiced)
	require.False(t, facts.ReceivableOpen, "its receivable has not opened yet (F4)")
	require.EqualValues(t, 3_000, facts.EarmarkedPaise, "the held token")
	got, err := freed(o.ID().String())
	require.NoError(t, err)
	require.EqualValues(t, 3_000, got)

	require.NoError(t, b.openReceivable(b.tx, o, inv))
	facts, err = money.GetOrderMoneyFacts(b.ctx, b.tid, o.ID().String(), "")
	require.NoError(t, err)
	billed := b.receivableOf(inv.ID().String()).outstanding + 3_000
	require.Equal(t, order.MoneyFacts{State: order.StateInvoiced, Invoiced: true, ReceivableOpen: true, BilledPaise: billed,
		OutstandingPaise: billed - 3_000, NewestAppliedOn: facts.NewestAppliedOn}, facts)
	require.False(t, facts.NewestAppliedOn.IsZero(), "the token's application is dated")
	got, err = freed(o.ID().String())
	require.NoError(t, err)
	require.EqualValues(t, 3_000, got, "invoiced, token applied: the bill took it in")

	// before the invoice: a cleared cheque of 5,000 and a held token of 3,000; another cheque still deposited
	p := b.newOrder(lead)
	held := b.tokenReceipt(p, 3_000)
	b.acceptToken(p, held)
	b.holdToken(p, held)
	cleared := b.chequeOf(lead, true, 5_000, p)
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: cleared, By: b.actor}))
	inHand := b.chequeOf(lead, true, 2_000, p)
	got, err = freed(p.ID().String())
	require.NoError(t, err)
	require.EqualValues(t, 8_000, got)
	besides, err := money.GetOrderMoneyFacts(b.ctx, b.tid, p.ID().String(), held.String())
	require.NoError(t, err)
	require.Zero(t, besides.EarmarkedPaise, "the receipt being cancelled is left out")
	require.EqualValues(t, 5_000, besides.NetPaymentsPaise)
	require.False(t, besides.NewestPaymentAt.IsZero())
	cheques, err := money.ListChequesInHandForOrder(b.ctx, b.tid, p.ID().String())
	require.NoError(t, err)
	require.Len(t, cheques, 1)
	require.Equal(t, inHand.String(), cheques[0].ID)
	require.EqualValues(t, 2_000, cheques[0].AmountPaise)
	require.Equal(t, "deposited", cheques[0].Status)

	_, err = money.GetOrderMoneyFacts(b.ctx, b.tid, uuid.NewString(), "")
	require.ErrorIs(t, err, order.ErrNotFound)
}

// holdToken is the money side of an accepted token, as the order_token_accepted subscriber runs it.
func (b moneyBooks) holdToken(o *order.Order, id receipt.ID) {
	b.t.Helper()
	require.NoError(b.t, command.NewHoldEarmarkHandler(b.tx, b.accounts(), tokenMoney(b.pool, b.tx)).
		Handle(b.ctx, command.HoldEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: id}))
}

// reload reads the order back, runs steps on it in its own transaction, and answers it as stored.
func (b moneyBooks) reload(o *order.Order, steps ...func(*order.Order) error) *order.Order {
	b.t.Helper()
	orders := adapters.NewOrderRepository(b.pool, b.tx)
	require.NoError(b.t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return orders.UpdateByID(ctx, b.tid, o.ID(), func(x *order.Order) (bool, error) {
			for _, step := range steps {
				if err := step(x); err != nil {
					return false, err
				}
			}
			return len(steps) > 0, nil
		})
	}))
	got, err := orders.GetByID(b.ctx, b.tid, o.ID())
	require.NoError(b.t, err)
	return got
}

// The saga on real books: an operator cancels a held token of a confirmed order and cancels the order too, keeping its
// money (a cleared cheque) as an advance. The receipt is cancelled under the customer's money lock, its event names the
// session's membership as the actor and the operator person as the author; the order's step (O then P) cancels the order
// with the money choice and records the step applied, its order state cancelled. The order stores its money choice; a
// redelivery records nothing more; the order's cancelled event names the operator person.
func TestApplyReceiptCancel_CancelOrderOnRealBooks(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	token := b.tokenReceipt(o, 3_000)
	b.acceptToken(o, token)
	b.holdToken(o, token)
	o = b.reload(o, b.confirmed)
	cleared := b.chequeOf(lead, true, 5_000, o)
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: cleared, By: b.actor}))
	person := uuid.NewString()
	session := membership.ID(uuid.NewString())

	require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: session,
		Author: creditapplication.Author{OperatorPersonID: person}, ReceiptID: token, Reason: "entered by mistake", Order: receipt.OrderCancel,
		Money: order.MoneyKeepAsAdvance}))
	cancelled := b.receiptOf(token)
	require.True(t, cancelled.IsCancelled())
	require.Equal(t, creditapplication.Author{OperatorPersonID: person}, cancelled.CancelledBy(), "the operator's cancel pair round trips")
	events := ordersOutboxOf[integrationevents.ReceiptCancelledV1](t, b.tid)
	require.Len(t, events, 1)
	ev := events[0]
	require.Equal(t, session.String(), ev.ByMembershipID)
	require.Equal(t, person, ev.CancelledByOperatorPersonID)
	require.Empty(t, ev.CancelledByMembershipID)
	require.Equal(t, "cancel_order", ev.OrderChoice)
	require.Equal(t, "keep_as_advance", ev.Money)
	require.EqualValues(t, 5_000, ev.MoneySeenPaise)

	cmd := command.ApplyReceiptCancelCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: token, Reason: ev.Reason, By: membership.ID(ev.ByMembershipID),
		OperatorPersonID: ev.CancelledByOperatorPersonID, ForOrder: receipt.ForOrder{Choice: receipt.OrderChoice(ev.OrderChoice),
			Money: order.MoneyChoice(ev.Money), MoneySeenPaise: ev.MoneySeenPaise}}
	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, cmd))
	got := b.reload(o)
	require.Equal(t, order.StateCancelled, got.State())
	require.Equal(t, order.MoneyKeepAsAdvance, got.CancelMoney(), "the money choice round trips")
	effect, err := adapters.NewReceiptOrderEffectRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, receipteffect.ID(token))
	require.NoError(t, err)
	require.Equal(t, receipteffect.Applied, effect.Status())
	require.Equal(t, order.StateCancelled, effect.OrderState())
	require.Equal(t, session, effect.By())
	require.Equal(t, o.ID().String(), effect.OrderID())

	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, cmd), "a redelivery")
	cancels := ordersOutboxOf[integrationevents.OrderCancelledV1](t, b.tid)
	require.Len(t, cancels, 1)
	require.Equal(t, person, cancels[0].CancelledByOperatorPersonID)
	require.Equal(t, session.String(), cancels[0].CancelledByMembership)
	require.Equal(t, "keep_as_advance", cancels[0].Money)
}

// The decision ledger on real books: written once in the order's transaction (ErrNoTx outside one), a second outcome for
// one receipt is ErrAlreadyRecorded, and a failed outcome round trips with its reason and the order's state.
func TestReceiptOrderEffectRepo_RoundTrip(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	token := b.tokenReceipt(o, 1_000)
	effects := adapters.NewReceiptOrderEffectRepository(b.pool, b.tx)
	e, err := receipteffect.New(receipteffect.NewInput{TenantID: b.tid, ReceiptID: receipteffect.ID(token), OrderID: o.ID().String(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonMoneyChanged, OrderState: order.StateConfirmed, By: b.actor, At: nowUTC()})
	require.NoError(t, err)
	require.ErrorIs(t, effects.Add(b.ctx, e), adapters.ErrNoTx)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return effects.Add(ctx, e) }))
	got, err := effects.GetByID(b.ctx, b.tid, receipteffect.ID(token))
	require.NoError(t, err)
	require.Equal(t, e, got)
	err = b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return effects.Add(ctx, e) })
	require.True(t, errors.Is(err, receipteffect.ErrAlreadyRecorded), "a second outcome: %v", err)
	_, err = effects.GetByID(b.ctx, b.tid, receipteffect.ID(uuid.NewString()))
	require.ErrorIs(t, err, receipteffect.ErrNotFound)
}

// The order money reads walk their indexes under a custom and a generic plan, with realistic statistics (5 companies of
// 6,000 orders, each with its receivable, two payments, a cheque allocated, two applications to its invoice and a few
// earmarked receipts; a recorded step for every fifth receipt), a cheque on every third payment and a cheque_return on
// every 33rd, beside a tail of 5,000 small companies:
//   - GetOrderMoneyFacts probes the order and its receivable by their keys, and reads the order's earmarked receipts
//     through idx_orders_receipts_order_earmarked, its payments through idx_orders_payments_tenant_order_received and
//     its invoice's applications through idx_orders_credit_apps_target, each fixing the company and the document;
//   - ListChequesInHandForOrder reads the order's allocations through idx_orders_cheque_allocations_order and each cheque
//     by cheques_pkey;
//   - the confirm's token check probes the receipt by its key (ReceiptTokenLivePaise), or the cheque line's payment by its
//     key and the cheque_return of the same cheque, order and presentation through uq_orders_payments_cheque_order
//     (ChequeTokenLivePaise);
//   - a cancel's refund reference probes uq_orders_payments_external_reference (IsPaymentReferenceTaken; a third of the
//     payments carry a reference);
//   - the cheque returns after a settlement read the order's payments through idx_orders_payments_tenant_order_received,
//     and its transfer receipt the customer's receipts through idx_orders_receipts_from_order from the settlement's
//     moment, the order probed by its key (GetReturnsAfterSettlement);
//   - GetReceiptOrderEffect probes the ledger's key.
//
// No Seq Scan and no Sort anywhere.
func TestOrderMoneyReads_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	const seed = "omr"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tables := []string{"orders.orders", "orders.receivables", "orders.receipts", "orders.payments", "orders.credit_applications", "orders.cheques",
		"orders.cheque_allocations", "orders.receipt_order_effects"}
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	var give []pgtest.Rows
	for _, table := range tables {
		give = append(give, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
			tail.Rows(table))
	}
	sharedPG.GiveBack(t, give...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// order g is company g % 5's, of customer md5(seed || 'c' || g % 400), invoiced by md5(seed || 'inv' || g)
	for _, s := range []string{
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
		        grand_total_paise, number_seq, invoice_id, confirmed_at, packed_at, invoiced_at, created_at, created_by_membership_id,
		        seller_membership_id, company_state_code, place_of_supply, round_off_rule)
		   SELECT md5($1::text || 'ord' || g)::uuid, md5($1::text || (g % 5))::uuid, gen_random_uuid(), md5($1::text || 'c' || (g % 400))::uuid,
		          'invoiced', '[]'::jsonb, 1000, 0, 1000, g + 1, md5($1::text || 'inv' || g)::uuid, now() - interval '3 days',
		          now() - interval '2 days', now() - interval '1 day', now() - interval '4 days', gen_random_uuid(), gen_random_uuid(), '29', '29', false
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'inv' || g)::uuid, md5($1::text || 'ord' || g)::uuid,
		          md5($1::text || 'c' || (g % 400))::uuid, 'INV/' || g, now(), 1000, 0, 0, 1000, now(), gen_random_uuid(), current_date + 30
		   FROM generate_series(0, 29999) g`,
		// receipt g: a third with no order, a third applied to theirs, a third pending, held or released by turns
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
		        earmark, earmark_reason, created_at, created_by_membership_id)
		   SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'c' || (g % 400))::uuid, 100, 'upi',
		          current_date - (g % 300), 100,
		          CASE WHEN g % 3 = 0 THEN NULL ELSE md5($1::text || 'ord' || (g % 30000))::uuid END,
		          CASE WHEN g % 3 = 0 THEN 'none' WHEN g % 3 = 1 THEN 'applied' ELSE (ARRAY['pending', 'held', 'released'])[1 + (g / 3) % 3] END,
		          CASE WHEN g % 3 = 2 AND (g / 3) % 3 = 2 THEN 'order_cancelled' ELSE '' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(0, 89999) g`,
		`INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, external_reference, customer_lead_id)
		   SELECT md5($1::text || 'pay' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'ord' || (g % 30000))::uuid,
		          CASE WHEN g % 33 = 0 THEN 'cheque_return' WHEN g % 7 = 0 AND g % 3 <> 0 THEN 'refund' ELSE 'full' END,
		          CASE WHEN g % 3 = 0 THEN 'cheque' ELSE 'neft' END, 100, now() - (g || ' minutes')::interval, now(), gen_random_uuid(),
		          CASE WHEN g % 3 = 0 THEN md5($1::text || 'pchq' || (g / 33))::uuid
		               WHEN g % 7 <> 0 THEN md5($1::text || 'pchq-line' || g)::uuid END,
		          CASE WHEN g % 3 = 0 OR g % 7 <> 0 THEN 1 END,
		          CASE WHEN g % 3 <> 0 AND g % 2 = 0 THEN 'UTR-' || g ELSE '' END,
		          md5($1::text || 'c' || ((g % 30000) % 400))::uuid
		   FROM generate_series(0, 59999) g`,
		`INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'ca' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'c' || (g % 400))::uuid, 'receipt',
		          md5($1::text || 'r' || g)::uuid, 'invoice', md5($1::text || 'inv' || (g % 30000))::uuid, 100, current_date - (g % 30),
		          now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(0, 59999) g`,
		`INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name, amount_paise, cheque_date,
		        received_on, state, deposited_on, cleared_on, created_by_membership_id, recorded_at, updated_at)
		   SELECT md5($1::text || 'chq' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'c' || (g % 400))::uuid, '123456', 'Bank', 'bank' || g,
		          'Drawer', 100, current_date, current_date, (ARRAY['in_hand', 'deposited', 'cleared'])[1 + g % 3],
		          CASE WHEN g % 3 > 0 THEN current_date END, CASE WHEN g % 3 = 2 THEN current_date END, gen_random_uuid(), now(), now()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.cheque_allocations (tenant_id, cheque_id, order_id, amount_paise, created_by_membership_id)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'chq' || g)::uuid, md5($1::text || 'ord' || g)::uuid, 100, gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'r' || g)::uuid, md5($1::text || 'ord' || (g % 30000))::uuid,
		          CASE WHEN g % 10 = 0 THEN 'failed' ELSE 'applied' END, CASE WHEN g % 10 = 0 THEN 'order_moved_on' ELSE '' END, 'invoiced', now(),
		          gen_random_uuid()
		   FROM generate_series(0, 89999, 5) g`,
	} {
		_, err = owner.Exec(ctx, s, seed)
		require.NoError(t, err)
	}
	for _, table := range tables {
		_, err = owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, tables...) // and analysed

	tid := pgtest.Company(seed, 0)
	key := func(tag string, g int) string {
		var id string
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || $2::text || $3::int)::uuid::text`, seed, tag, g).Scan(&id))
		return id
	}
	plans := func(name string, named map[string]any) map[string]string {
		st := pgtest.ShippedStatement(t, "sql/"+map[bool]string{true: "receipt_order_effects.sql", false: "order_money.sql"}[name == "GetReceiptOrderEffect"], name)
		return st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, named)...)
	}

	for _, except := range []any{nil, key("r", 5)} {
		for mode, plan := range plans("GetOrderMoneyFacts", map[string]any{"tenant_id": tid, "order_id": key("ord", 5), "except_receipt_id": except}) {
			what := fmt.Sprintf("GetOrderMoneyFacts %s (except %v)", mode, except)
			pgtest.UniqueKeysWith(t, ordersPool(t), "orders.orders", "id").RequireProbes(t, plan, what)
			pgtest.UniqueKeysWith(t, ordersPool(t), "orders.receivables", "invoice_id").RequireProbes(t, plan, what)
			for table, want := range map[string]map[string]string{
				"receipts":            {"idx_orders_receipts_order_earmarked": "order_id"},
				"payments":            {"idx_orders_payments_tenant_order_received": "order_id"},
				"credit_applications": {"idx_orders_credit_apps_target": "target_id"},
			} {
				requireOnlyThroughIndexes(t, plan, what, table, want)
			}
		}
	}
	for mode, plan := range plans("ListChequesInHandForOrder", map[string]any{"tenant_id": tid, "order_id": key("ord", 5)}) {
		what := "ListChequesInHandForOrder " + mode
		requireOnlyThroughIndexes(t, plan, what, "cheque_allocations", map[string]string{"idx_orders_cheque_allocations_order": "order_id"})
		requireOnlyThroughIndexes(t, plan, what, "cheques", map[string]string{"cheques_pkey": "id"})
	}
	for mode, plan := range plans("SumChequesInHandAllocatedToOrder", map[string]any{"tenant_id": tid, "order_id": key("ord", 5)}) {
		what := "SumChequesInHandAllocatedToOrder " + mode
		requireOnlyThroughIndexes(t, plan, what, "cheque_allocations", map[string]string{"idx_orders_cheque_allocations_order": "order_id"})
		requireOnlyThroughIndexes(t, plan, what, "cheques", map[string]string{"cheques_pkey": "id"})
	}
	for mode, plan := range plans("ReceiptTokenLivePaise", map[string]any{"tenant_id": tid, "receipt_id": key("r", 5)}) {
		what := "ReceiptTokenLivePaise " + mode
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, what)
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.receipts", "id").RequireProbes(t, plan, what)
	}
	for mode, plan := range plans("ChequeTokenLivePaise", map[string]any{"tenant_id": tid, "payment_id": key("pay", 3)}) {
		what := "ChequeTokenLivePaise " + mode
		requireOnlyThroughIndexes(t, plan, what, "payments", map[string]string{"payments_pkey": "id", "uq_orders_payments_cheque_order": "cheque_id"})
	}
	for mode, plan := range plans("IsPaymentReferenceTaken", map[string]any{"tenant_id": tid, "reference": "UTR-4"}) {
		what := "IsPaymentReferenceTaken " + mode
		requireOnlyThroughIndexes(t, plan, what, "payments", map[string]string{"uq_orders_payments_external_reference": "external_reference"})
	}
	for mode, plan := range plans("GetReturnsAfterSettlement", map[string]any{"tenant_id": tid, "order_id": key("ord", 5), "settled_at": time.Now().Add(-time.Hour)}) {
		what := "GetReturnsAfterSettlement " + mode
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.orders", "id").RequireProbes(t, plan, what)
		requireOnlyThroughIndexes(t, plan, what, "payments", map[string]string{"idx_orders_payments_tenant_order_received": "order_id"})
		requireOnlyThroughIndexes(t, plan, what, "receipts", map[string]string{"idx_orders_receipts_from_order": "from_order_id"})
		// the receipts are those the order came from: its key is the Index Cond (the customer and the moment are residual of its one or two)
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			if n.Relation == "receipts" {
				require.Contains(t, n.IndexCond, "from_order_id = ", "%s reads receipts without the order they came from:\n%s", what, plan)
			}
		})
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.order_cancel_settlements", "order_id").RequireProbes(t, plan, what)
	}
	for mode, plan := range plans("GetReceiptOrderEffect", map[string]any{"tenant_id": tid, "receipt_id": key("r", 5)}) {
		what := "GetReceiptOrderEffect " + mode
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, what)
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.receipt_order_effects", "receipt_id").RequireKeyReadsToProbe(t, plan, what)
	}
}

// stepOf is the order's step of the company's one receipt cancel, as the receipt_cancelled subscriber builds it from the
// event in the outbox (no refund instruction in these books).
func (b moneyBooks) stepOf() command.ApplyReceiptCancelCommand {
	b.t.Helper()
	events := ordersOutboxOf[integrationevents.ReceiptCancelledV1](b.t, b.tid)
	require.Len(b.t, events, 1)
	ev := events[0]
	return command.ApplyReceiptCancelCommand{TenantID: b.tid, OrderID: order.ID(ev.OrderID), ReceiptID: receipt.ID(ev.ReceiptID), Reason: ev.Reason,
		By: membership.ID(ev.ByMembershipID), OperatorPersonID: ev.CancelledByOperatorPersonID, ForOrder: receipt.ForOrder{
			Choice: receipt.OrderChoice(ev.OrderChoice), OrderStateSeen: order.State(ev.OrderStateSeen), Money: order.MoneyChoice(ev.Money),
			MoneySeenPaise: ev.MoneySeenPaise}}
}

// heldTokenOn records a token receipt of 3,000 for the order, has the order take it and holds it, and returns the
// order as stored after steps and the receipt.
func (b moneyBooks) heldTokenOn(o *order.Order, steps ...func(*order.Order) error) (*order.Order, receipt.ID) {
	b.t.Helper()
	token := b.tokenReceipt(o, 3_000)
	b.acceptToken(o, token)
	b.holdToken(o, token)
	return b.reload(o, steps...), token
}

// cancelOrderWithToken cancels the token receipt by the books' member, choosing to cancel its order (no other money on
// it: no money choice).
func (b moneyBooks) cancelOrderWithToken(token receipt.ID) {
	b.t.Helper()
	require.NoError(b.t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: token, Reason: "entered by mistake", Order: receipt.OrderCancel}))
}

// requireStep is the order as the step left it and the step's recorded outcome, read through the repositories.
func (b moneyBooks) requireStep(o *order.Order, token receipt.ID, status receipteffect.Status, reason receipteffect.Reason, state order.State) {
	b.t.Helper()
	got := b.reload(o)
	require.Equal(b.t, state, got.State())
	_, has := got.TokenRef()
	require.False(b.t, has, "the order no longer names the cancelled receipt")
	e, err := adapters.NewReceiptOrderEffectRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, receipteffect.ID(token))
	require.NoError(b.t, err)
	require.Equal(b.t, status, e.Status())
	require.Equal(b.t, reason, e.Reason())
	require.Equal(b.t, state, e.OrderState())
	require.Empty(b.t, ordersOutboxOf[integrationevents.OrderCancelledV1](b.t, b.tid), "the order is not cancelled")
}

// F3a on real books: cancel_order is chosen on a token_paid order with nothing else on it; a cheque of 2,000 for the
// order clears before the order's step. The step reads the money again under the order's lock and the customer's, finds
// it changed and records failed / money_changed. It takes only the cancelled token off: the order goes back to
// quotation_approved (both choices it offered leave token_paid), never left token_paid on money that is gone, and is not
// cancelled. A redelivery records nothing more.
func TestApplyReceiptCancel_MoneyChangedOnRealBooks(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, token := b.heldTokenOn(b.newOrder(lead))
	require.Equal(t, order.StateTokenPaid, o.State())
	b.cancelOrderWithToken(token)
	step := b.stepOf()
	require.Equal(t, order.StateTokenPaid, step.ForOrder.OrderStateSeen, "order_state_seen round trips")
	require.Zero(t, step.ForOrder.MoneySeenPaise)
	cleared := b.chequeOf(lead, true, 2_000, o)
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: cleared, By: b.actor}))

	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, step))
	b.requireStep(o, token, receipteffect.Failed, receipteffect.ReasonMoneyChanged, order.StateQuotationApproved)
	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, step), "a redelivery")
	b.requireStep(o, token, receipteffect.Failed, receipteffect.ReasonMoneyChanged, order.StateQuotationApproved)
}

// Q7 on real books: cancel_order is chosen on a confirmed order, which is packed and invoiced before its step runs. The
// step records failed / order_moved_on with the order's state (invoiced); the order is not cancelled and only its ref to
// the cancelled receipt goes.
func TestApplyReceiptCancel_OrderMovedOnOnRealBooks(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, token := b.heldTokenOn(b.newOrder(lead), b.confirmed)
	b.cancelOrderWithToken(token)
	step := b.stepOf()
	require.Equal(t, order.StateConfirmed, step.ForOrder.OrderStateSeen)
	o = b.reload(o, b.packed)
	b.issue(o, nowUTC(), invoice.Issuer{MembershipID: b.actor})

	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, step))
	b.requireStep(o, token, receipteffect.Failed, receipteffect.ReasonOrderMovedOn, order.StateInvoiced)
}

// R1/R3: the order's step of a receipt cancel (O, then P for cancel_order) and a cheque clearance of the same customer
// (P, then the cheque; its payment names the order, a KEY SHARE that the step's FOR NO KEY UPDATE never waits for)
// queue on P whichever goes first, and both commit; 40P01 never. The cheque came after the cancel, so the step finds
// the money changed either way: in hand (the step first) or cleared (the clearance first).
func TestMoneyLock_ReceiptCancelStepAndChequeClearanceOfItsCustomerQueue(t *testing.T) {
	for _, stepFirst := range []bool{true, false} {
		name := map[bool]string{true: "the step holds O and P", false: "the clearance holds P"}[stepFirst]
		// arch-test:serial — the two writers of one pair, one after the other: each holds a lock on the shared container while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			o, token := b.heldTokenOn(b.newOrder(lead), b.confirmed)
			b.cancelOrderWithToken(token)
			cmd := b.stepOf()
			cheque := b.chequeOf(lead, true, 2_000, o)
			step := func(uow pg.UnitOfWork) error { return b.applyReceiptCancel(uow).Handle(b.ctx, cmd) }
			clear := func(uow pg.UnitOfWork) error {
				return b.clearCheque(uow).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: cheque, By: b.actor})
			}
			var queued, e1, e2 error
			if stepFirst {
				queued, e1, e2 = pair(t, b, advisoryWait, step, func() error { return clear(b.tx) })
			} else {
				queued, e1, e2 = pair(t, b, advisoryWait, clear, func() error { return step(b.tx) })
			}
			requireQueuedNoDeadlock(t, queued, e1, e2)
			b.requireStep(o, token, receipteffect.Failed, receipteffect.ReasonMoneyChanged, order.StateConfirmed)
			paid, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
			require.NoError(t, err)
			require.Len(t, paid, 1, "the cheque cleared")
		})
	}
}

// receiptRead is the receipt read over the real books, for a whole-company caller.
func (b moneyBooks) receiptRead(id receipt.ID) query.ReceiptView {
	b.t.Helper()
	v, err := query.NewGetReceiptHandler(b.receipts(), b.refunds(), adapters.NewReceiptOrderEffectRepository(b.pool, b.tx),
		adapters.NewOrderRepository(b.pool, b.tx), noLeadSource{},
		query.NewReceiptCancelOfferHandler(b.applications(), adapters.NewCreditBalances(b.pool, b.tx), adapters.NewOrderMoney(b.pool, b.tx))).Handle(b.ctx, query.GetReceiptQuery{TenantID: b.tid, ReceiptID: id, Scope: leadscope.All()})
	require.NoError(b.t, err)
	return v
}

// orderEffects is the order read's failed receipt effects over the real books.
func (b moneyBooks) orderEffects(o *order.Order) []query.ReceiptEffectView {
	b.t.Helper()
	got, err := query.NewOrderReceiptEffectsHandler(adapters.NewReceiptOrderEffectRepository(b.pool, b.tx)).
		Handle(b.ctx, query.OrderReceiptEffectsQuery{TenantID: b.tid, OrderID: o.ID().String()})
	require.NoError(b.t, err)
	return got
}

// Task 13 (moved from T9, F11): the reads of a receipt cancel's order step on real books. A token receipt cancelled with
// back_to_quotation reads pending while its order still names it, then applied with the state the step left the order
// in; the order lists no failed effect. One cancelled with cancel_order while its order moved on (packed and invoiced
// before the step) reads failed / order_moved_on with the order's state, and the order's receipt_effects list it with the
// receipt's number.
func TestReceiptRead_OrderEffectAndTheOrdersReceiptEffects(t *testing.T) {
	b := newMoneyBooks(t)
	o, token := b.heldTokenOn(b.newOrder(uuid.NewString()))
	require.Nil(t, b.receiptRead(token).OrderEffect, "a held token not cancelled has no order step")
	require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: token, Reason: "entered by mistake", Order: receipt.OrderBackToQuotation}))
	v := b.receiptRead(token)
	require.Equal(t, &query.OrderEffectView{Status: query.OrderEffectPending}, v.OrderEffect, "the order still names the receipt")
	require.NotNil(t, v.CancelledAt)
	require.False(t, v.Stalled, "a fresh cancel waits for nothing yet")
	require.NoError(t, b.applyReceiptCancel(b.tx).Handle(b.ctx, b.stepOf()))
	require.Equal(t, &query.OrderEffectView{Status: query.OrderEffectApplied, OrderState: string(order.StateQuotationApproved)}, b.receiptRead(token).OrderEffect)
	require.Empty(t, b.orderEffects(o), "an applied step is no failed effect")

	moved := newMoneyBooks(t)
	o, token = moved.heldTokenOn(moved.newOrder(uuid.NewString()), moved.confirmed)
	moved.cancelOrderWithToken(token)
	o = moved.reload(o, moved.packed)
	moved.issue(o, nowUTC(), invoice.Issuer{MembershipID: moved.actor})
	require.NoError(t, moved.applyReceiptCancel(moved.tx).Handle(moved.ctx, moved.stepOf()))
	v = moved.receiptRead(token)
	require.Equal(t, &query.OrderEffectView{Status: query.OrderEffectFailed, Reason: string(receipteffect.ReasonOrderMovedOn),
		OrderState: string(order.StateInvoiced)}, v.OrderEffect)
	effects := moved.orderEffects(o)
	require.Len(t, effects, 1)
	require.Equal(t, token.String(), effects[0].ReceiptID)
	require.Equal(t, v.Number, effects[0].ReceiptNumber)
	require.Equal(t, string(receipteffect.ReasonOrderMovedOn), effects[0].Reason)
	require.Equal(t, string(order.StateInvoiced), effects[0].OrderState)
}

// AC3b B: a failed notice is dismissed once, with who and why; the order read stops listing it, the receipt's own history still
// shows both the failed outcome and the dismissal, and the failed row is never touched.
func TestReceiptEffectDismissal_RoundTripAndTheOrderReadStopsListingIt(t *testing.T) {
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	token := b.tokenReceipt(o, 1_000)
	effects := adapters.NewReceiptOrderEffectRepository(b.pool, b.tx)
	dismissals := adapters.NewReceiptEffectDismissalRepository(b.pool)
	e, err := receipteffect.New(receipteffect.NewInput{TenantID: b.tid, ReceiptID: receipteffect.ID(token), OrderID: o.ID().String(),
		Status: receipteffect.Failed, Reason: receipteffect.ReasonMoneyChanged, OrderState: order.StateConfirmed, By: b.actor, At: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return effects.Add(ctx, e) }))
	require.Len(t, b.orderEffects(o), 1)

	person := uuid.NewString()
	d, err := receipteffect.Dismiss(e, receipteffect.DismissInput{By: creditapplication.Author{OperatorPersonID: person}, Reason: "Fixed the order by hand.", At: nowUTC()})
	require.NoError(t, err)
	require.ErrorIs(t, dismissals.Add(b.ctx, d), adapters.ErrNoTx)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return dismissals.Add(ctx, d) }))
	err = b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return dismissals.Add(ctx, d) })
	require.ErrorIs(t, err, receipteffect.ErrAlreadyDismissed)

	got, err := effects.GetByID(b.ctx, b.tid, receipteffect.ID(token))
	require.NoError(t, err)
	require.Equal(t, receipteffect.Failed, got.Status(), "the failed row stays")
	require.NotNil(t, got.Dismissal())
	require.Equal(t, d, *got.Dismissal())
	require.Equal(t, creditapplication.Author{OperatorPersonID: person}, got.Dismissal().By(), "one author: no membership")
	require.Empty(t, b.orderEffects(o), "the order read stops listing a dismissed notice")
}

// AC3b B: a token receipt's retry restarts only its stall clock: the list reads pending_since from the retry, the receipt's own
// created_at stays.
func TestReceiptRepo_ARetryRestartsTheStallClock(t *testing.T) {
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	r := b.newReceipt(o.CustomerLeadID().String(), func(in *receipt.NewInput) { in.OrderID = o.ID().String() })
	b.addReceipt(r)
	require.Equal(t, r.CreatedAt(), b.receiptOf(r.ID()).PendingSince())

	later := nowUTC().Add(2 * time.Hour)
	b.updateReceipt(r, func(x *receipt.Receipt) error { return x.ResendToken(b.actor, later) })
	got := b.receiptOf(r.ID())
	require.WithinDuration(t, later, got.PendingSince(), time.Millisecond)
	require.Equal(t, r.CreatedAt(), got.CreatedAt())
	b.requireStoredReceipt(got)
}

// AC3b part 3: a cancelled receipt keeps its word to its order (the choice, what was shown, the refund instruction and the
// actor) and when it was last sent; a retry restarts only that moment, and the list's stall clock reads it.
func TestReceiptRepo_ACancelKeepsItsWordToTheOrderAndARetryRestartsTheClock(t *testing.T) {
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	r := b.newReceipt(o.CustomerLeadID().String(), func(in *receipt.NewInput) { in.OrderID = o.ID().String() })
	b.addReceipt(r)
	b.updateReceipt(r, func(x *receipt.Receipt) error { x.HoldEarmark(nowUTC()); return nil })
	word := receipt.ForOrder{Choice: receipt.OrderCancel, Money: order.MoneyRefund, MoneySeenPaise: 5_000, OrderStateSeen: order.StateTokenPaid,
		Refund: &order.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}}
	cancelled := nowUTC()
	b.updateReceipt(r, func(x *receipt.Receipt) error {
		return x.Cancel("entered twice", creditapplication.Author{MembershipID: b.actor}, b.actor, word, cancelled)
	})
	got := b.receiptOf(r.ID())
	req, ok := got.CancelRequest()
	require.True(t, ok)
	require.Equal(t, receipt.CancelRequest{Actor: b.actor, ForOrder: word, RequestedAt: cancelled}, req)
	b.requireStoredReceipt(got)

	later := cancelled.Add(2 * time.Hour)
	b.updateReceipt(r, func(x *receipt.Receipt) error { return x.ResendCancel(later) })
	again, _ := b.receiptOf(r.ID()).CancelRequest()
	require.WithinDuration(t, later, again.RequestedAt, time.Millisecond)
	require.Equal(t, word, again.ForOrder)
	require.WithinDuration(t, cancelled, *b.receiptOf(r.ID()).CancelledAt(), time.Millisecond, "the cancel's own moment stays")
}

// AC3b fix wave m6: the dismissals table itself accepts a dismissal of any step, so the domain is the guard: an applied step
// read back from the database is refused (ErrNothingToDismiss), and no dismissal is written for it.
func TestReceiptEffectDismissal_AnAppliedStepIsRefusedByTheDomain(t *testing.T) {
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString())
	token := b.tokenReceipt(o, 1_000)
	effects := adapters.NewReceiptOrderEffectRepository(b.pool, b.tx)
	applied, err := receipteffect.New(receipteffect.NewInput{TenantID: b.tid, ReceiptID: receipteffect.ID(token), OrderID: o.ID().String(),
		Status: receipteffect.Applied, OrderState: order.StateConfirmed, By: b.actor, At: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return effects.Add(ctx, applied) }))

	stored, err := effects.GetByID(b.ctx, b.tid, receipteffect.ID(token))
	require.NoError(t, err)
	require.Equal(t, receipteffect.Applied, stored.Status())
	_, err = receipteffect.Dismiss(stored, receipteffect.DismissInput{By: creditapplication.Author{MembershipID: b.actor}, Reason: "Fixed the order by hand.", At: nowUTC()})
	require.ErrorIs(t, err, receipteffect.ErrNothingToDismiss)
	again, err := effects.GetByID(b.ctx, b.tid, receipteffect.ID(token))
	require.NoError(t, err)
	require.Nil(t, again.Dismissal(), "nothing was written")
}
