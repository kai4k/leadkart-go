//go:build integration

// arch-test:no-timeout-needed — per-test clone database; every step is one short transaction on t.Context().
// arch-test:sql-contract — the token saga on real Postgres: a receipt recorded for an order, the order's answer in its
// own transaction, the money side's hold or release under the customer's money lock, and the held token applied to the
// invoice by the invoice's money step.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// tokenMoney is the money side of the token saga on real books, as the worker wires it.
func tokenMoney(pool *pgxpool.Pool, tx *pg.Transactor) command.TokenMoney {
	return command.TokenMoney{Receipts: adapters.NewReceiptRepository(pool, tx), Applications: adapters.NewCreditApplicationRepository(pool, tx),
		Balances: adapters.NewCreditBalances(pool, tx), Invoices: adapters.NewInvoiceRepository(pool, tx), Terms: adapters.NewPolicyReplicaRepository(pool, tx),
		Now: time.Now, NewApplicationID: newApplicationID}
}

// recordReceiptOn is [moneyBooks.recordReceipt] in the unit of work uow.
func (b moneyBooks) recordReceiptOn(uow pg.UnitOfWork) command.RecordReceiptHandler {
	return command.NewRecordReceiptHandler(uow, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), b.applications(),
		adapters.NewCreditBalances(b.pool, b.tx), adapters.NewDocumentNumberAllocator(b.pool), invoicetest.Parties{}, adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, newApplicationID)
}

// tokenReceipt records a receipt of amount for the order and returns its id.
func (b moneyBooks) tokenReceipt(o *order.Order, amount int64) receipt.ID {
	b.t.Helper()
	res, err := b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, CustomerLeadID: o.CustomerLeadID().String(),
		AmountPaise: amount, Method: string(payment.MethodUPI), OrderID: o.ID().String()})
	require.NoError(b.t, err)
	return res.ReceiptID
}

// acceptToken is the order's answer to the receipt, as the receipt_recorded subscriber runs it.
func (b moneyBooks) acceptToken(o *order.Order, id receipt.ID) {
	b.t.Helper()
	require.NoError(b.t, command.NewAcceptTokenReceiptHandler(b.tx, adapters.NewOrderRepository(b.pool, b.tx), b.receipts(),
		adapters.NewTokenAnswerRepository(b.pool, b.tx), adapters.NewOutboxEnqueuer(), time.Now).
		Handle(b.ctx, command.AcceptTokenReceiptCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: id, By: b.actor}))
}

// creditToApply is what stands to the customer's credit (orders.customer_credit_to_apply_paise).
func (b moneyBooks) creditToApply(lead string) int64 {
	b.t.Helper()
	var got int64
	require.NoError(b.t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		tx, _ := pg.TxFromContext(ctx)
		var err error
		got, err = ownerseed.New(tx).OrdersIZCustomerCreditToApply(ctx, ownerseed.OrdersIZCustomerCreditToApplyParams{TenantID: b.tid.String(), CustomerLeadID: lead})
		return err
	}))
	return got
}

// An order cancelled while its token receipt is pending: the order refuses the receipt (order_cancelled) in its own
// transaction; the refusal releases nothing (final money review I2: the settlement owns the cancelled order's money), and
// the settlement releases it with that reason, kept as the person chose: the receipt's money is the customer's credit to
// apply.
func TestTokenSaga_OrderCancelledWhileTokenPending(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	id := b.tokenReceipt(o, 30_000)
	before := b.creditToApply(lead)
	require.NoError(t, b.cancelOrder(b.tx, o, order.MoneyKeepAsAdvance, nil), "the pending token is money on the order: the person keeps it as an advance")
	_ = ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid) // drain what came before

	b.acceptToken(o, id)
	refused := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	require.Len(t, refused, 1)
	require.Equal(t, string(receipt.ReleaseOrderCancelled), refused[0].Reason)
	require.Equal(t, id.String(), refused[0].ReceiptID)
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).Handle(b.ctx, command.ReleaseEarmarkCommand{
		TenantID: b.tid, OrderID: o.ID(), ReceiptID: id, Reason: receipt.ReleaseReason(refused[0].Reason)}))

	require.Equal(t, receipt.EarmarkPending, b.receiptOf(id).Earmark(), "the refusal leaves the money to the settlement")
	b.settle(b.cancelledStep(o))
	b.requireSettled(o, cancelsettlement.MoneyKeep, 30_000, 0)
	got, err := b.receipts().GetByID(b.ctx, b.tid, id)
	require.NoError(t, err)
	require.Equal(t, receipt.EarmarkReleased, got.Earmark())
	require.Equal(t, receipt.ReleaseOrderCancelled, got.EarmarkReason())
	require.Equal(t, before+30_000, b.creditToApply(lead), "the released money is credit to apply")
}

// Task 7 review C1, on real books: the order's answer is stored beside its decision and a redelivery reads it back. A
// receipt refused because a cleared cheque paid the token is refused again, with the same reason, after the cheque
// bounced and the order went back to waiting for its token; the order never takes it. The answer is written once (the
// key refuses a second).
func TestTokenSaga_ARefusalSurvivesTheChequeBounce(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	id := b.tokenReceipt(o, 30_000) // pending: the order has not seen it yet
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: b.cheque(lead, true, o), By: b.actor}))
	paid, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
	require.NoError(t, err)
	require.Len(t, paid, 1)
	cheque := order.TokenRef{Kind: order.TokenChequePayment, ID: paid[0].ID().String()}
	orders := adapters.NewOrderRepository(b.pool, b.tx)
	onOrder := func(fn func(*order.Order) (bool, error)) {
		t.Helper()
		require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return orders.UpdateByID(ctx, b.tid, o.ID(), fn) }))
	}
	onOrder(func(x *order.Order) (bool, error) { return true, x.RecordToken(cheque, b.actor, nowUTC()) }) // the cheque's token first
	_ = ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)

	b.acceptToken(o, id)
	first := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	require.Len(t, first, 1)
	require.Equal(t, "token_already_recorded", first[0].Reason)

	onOrder(func(x *order.Order) (bool, error) { return x.ReopenToken(cheque, b.actor, nowUTC()) }) // the cheque bounced
	b.acceptToken(o, id)                                                                            // receipt_recorded redelivered
	again := ordersOutboxOf[integrationevents.OrderTokenRefusedV1](t, b.tid)
	require.Equal(t, []integrationevents.OrderTokenRefusedV1{first[0], first[0]}, again, "the same answer again, the same reason")
	require.Empty(t, ordersOutboxOf[integrationevents.OrderTokenAcceptedV1](t, b.tid))
	got, err := orders.GetByID(b.ctx, b.tid, o.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, got.State(), "no token_paid")

	answers := adapters.NewTokenAnswerRepository(b.pool, b.tx)
	stored, err := answers.GetByID(b.ctx, b.tid, tokenanswer.ID(id))
	require.NoError(t, err)
	require.Equal(t, tokenanswer.Refused, stored.Outcome())
	require.Equal(t, tokenanswer.ReasonTokenAlreadyRecorded, stored.Reason())
	require.Equal(t, b.actor, stored.By(), "the member who recorded the receipt")
	second, err := tokenanswer.New(tokenanswer.NewInput{TenantID: b.tid, OrderID: o.ID().String(), ReceiptID: tokenanswer.ID(id),
		Outcome: tokenanswer.Accepted, By: b.actor, At: nowUTC()})
	require.NoError(t, err)
	require.ErrorIs(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error { return answers.Add(ctx, second) }),
		tokenanswer.ErrAlreadyAnswered)
}

// On real books: a token held before the invoice is applied by the invoice's money step, up to what the invoice owes,
// by the invoice's issuer (an operator person here), dated the invoice's business day; the step handled again applies
// nothing more.
func TestTokenSaga_HeldTokenAppliedOnRealBooks(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o := b.newOrder(lead)
	id := b.tokenReceipt(o, 30_000)
	b.acceptToken(o, id)
	accepted := ordersOutboxOf[integrationevents.OrderTokenAcceptedV1](t, b.tid)
	require.Len(t, accepted, 1)
	hold := command.NewHoldEarmarkHandler(b.tx, b.accounts(), tokenMoney(b.pool, b.tx))
	require.NoError(t, hold.Handle(b.ctx, command.HoldEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: id}))

	orders := adapters.NewOrderRepository(b.pool, b.tx)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return orders.UpdateByID(ctx, b.tid, o.ID(), func(x *order.Order) (bool, error) {
			if err := b.confirmed(x); err != nil {
				return false, err
			}
			return true, b.packed(x)
		})
	}))
	operator := uuid.NewString()
	inv := b.issue(o, nowUTC(), invoice.Issuer{OperatorPersonID: operator})
	require.NoError(t, b.openReceivable(b.tx, o, inv))
	owed, found := b.receivable(inv)
	require.True(t, found)
	require.Equal(t, inv.GrandTotalPaise()-30_000, owed, "the invoice's money step applied the held token")

	require.NoError(t, b.openReceivable(b.tx, o, inv))
	require.NoError(t, hold.Handle(b.ctx, command.HoldEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: id}))
	owed, _ = b.receivable(inv)
	require.Equal(t, inv.GrandTotalPaise()-30_000, owed, "redeliveries apply nothing more")
	got, err := b.receipts().GetByID(b.ctx, b.tid, id)
	require.NoError(t, err)
	require.Equal(t, receipt.EarmarkApplied, got.Earmark())
	require.Zero(t, got.OnAccountPaise())
	apps, err := b.applications().ListLiveBySource(b.ctx, b.tid, id.String())
	require.NoError(t, err)
	require.Len(t, apps, 1, "applied once")
	require.EqualValues(t, 30_000, apps[0].AmountPaise())
	require.Equal(t, creditapplication.Author{OperatorPersonID: operator}, apps[0].Author())
	require.Equal(t, inv.ID().String(), apps[0].TargetID())
}
