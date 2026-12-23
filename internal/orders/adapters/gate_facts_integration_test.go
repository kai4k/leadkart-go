//go:build integration

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// bounded is the books' context with the test's time limit.
func bounded(t *testing.T, parent context.Context) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// storePayment stores the company's default policy with edit applied to its payment rules, as version.
func (b moneyBooks) storePayment(version int, edit func(*commercepolicy.Payment)) {
	b.t.Helper()
	pol := commercepolicy.Default()
	edit(&pol.Payment)
	stored, err := adapters.NewPolicyReplicaRepository(b.pool, b.tx).StoreIfNewer(tenancy.WithID(b.t.Context(), tenancy.ID(b.tid.String())), b.tid,
		commercepolicy.Versioned{Version: int64(version), Policy: pol})
	require.NoError(b.t, err)
	require.True(b.t, stored)
}

func (b moneyBooks) orderRead(o *order.Order) *query.OrderView {
	b.t.Helper()
	h := query.NewGetOrderHandler(adapters.NewOrderRepository(b.pool, b.tx), noLeadSource{}, query.WithGateFacts(adapters.NewGateFacts(b.pool, b.tx)))
	v, err := h.Handle(b.ctx, query.GetOrderQuery{TenantID: b.tid, OrderID: o.ID(), Scope: leadscope.All()})
	require.NoError(b.t, err)
	return v
}

func (b moneyBooks) gateFacts(o *order.Order) query.GateFacts {
	b.t.Helper()
	f, err := adapters.NewGateFacts(b.pool, b.tx).GateFacts(b.ctx, b.tid, b.reload(o))
	require.NoError(b.t, err)
	return f
}

// Before confirm the read judges the live policy; after it, the amount the confirm kept.
func TestOrderRead_AdvanceBeforeAndAfterConfirm(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	percent := func(bps int64) func(*commercepolicy.Payment) {
		return func(p *commercepolicy.Payment) { p.AdvanceMode, p.AdvanceValue = commercepolicy.AdvancePercent, bps }
	}
	b.storePayment(1, percent(2500))

	unpaid := b.newOrder("11111111-1111-4111-8111-111111111111")
	got := b.orderRead(unpaid)
	require.Equal(t, &query.AdvanceView{Mode: "percent", RequiredPaise: 23_625}, got.Advance)
	require.Nil(t, got.DispatchGate, "not invoiced")

	b.storePayment(2, func(p *commercepolicy.Payment) { p.AdvanceMode, p.AdvanceValue = commercepolicy.AdvanceFixed, 2_000 })
	paid, _ := b.heldTokenOn(b.newOrder("22222222-2222-4222-8222-222222222222"))
	require.Equal(t, &query.AdvanceView{Mode: "fixed", RequiredPaise: 2_000, PaidPaise: 3_000, Met: true}, b.orderRead(paid).Advance)

	paid = b.reload(paid, func(o *order.Order) error {
		return o.Confirm(order.ConfirmInput{Actor: b.actor, Now: nowUTC(), ReservationRequestID: "33333333-3333-4333-8333-333333333333",
			AdvanceRequiredPaise: 2_000, AdvancePaidPaise: 3_000})
	})
	b.storePayment(3, percent(5000))
	require.Equal(t, &query.AdvanceView{Mode: "percent", RequiredPaise: 2_000, PaidPaise: 3_000, Met: true}, b.orderRead(paid).Advance)
}

func TestOrderRead_DispatchGateFullPayment(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	fullPayment := func(chequesCount bool) func(*commercepolicy.Payment) {
		return func(p *commercepolicy.Payment) {
			p.DispatchGate, p.ChequeInHandMeetsGate = commercepolicy.DispatchGateFullPay, chequesCount
		}
	}
	b.storePayment(1, fullPayment(true))
	lead := "44444444-4444-4444-8444-444444444444"
	o, inv := b.invoicedAndOpen(lead)
	owed, found := b.receivable(inv)
	require.True(t, found)
	require.Positive(t, owed)

	got := b.orderRead(o).DispatchGate
	require.Equal(t, &query.GateAnswer{Rule: "full_payment", NeededPaise: owed}, got)

	b.chequeOf(lead, false, owed, o)
	got = b.orderRead(o).DispatchGate
	require.Equal(t, &query.GateAnswer{Rule: "full_payment", Met: true, NeededPaise: owed, CountedPaise: owed, ChequesInHandPaise: owed}, got)

	b.storePayment(2, fullPayment(false))
	got = b.orderRead(o).DispatchGate
	require.Equal(t, &query.GateAnswer{Rule: "full_payment", NeededPaise: owed, ChequesInHandPaise: owed}, got)
}

// A cheque that pays several orders counts for each at that order's share only, and not at all once returned.
func TestGateFacts_CountsOnlyTheOrdersShareOfACheque(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	lead := "55555555-5555-4555-8555-555555555555"
	first, second := b.newOrder(lead), b.newOrder(lead)
	id := b.chequeOf(lead, true, 1_000, first, second)
	require.Equal(t, int64(1_000), b.gateFacts(first).ChequesInHandPaise)
	require.Equal(t, int64(1_000), b.gateFacts(second).ChequesInHandPaise)

	b.bounceCleared(id)
	require.Zero(t, b.gateFacts(first).ChequesInHandPaise)
}

func TestOrderRead_BouncedChequeTokenIsNotPaid(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	b.storePayment(1, func(p *commercepolicy.Payment) { p.AdvanceMode = commercepolicy.AdvanceAnyAmount })
	lead := "66666666-6666-4666-8666-666666666666"
	o := b.newOrder(lead)
	id := b.chequeToken(lead, o)
	require.Equal(t, &query.AdvanceView{Mode: "any_amount", RequiredPaise: 1, PaidPaise: 2_000, Met: true}, b.orderRead(o).Advance)

	b.bounceCleared(id)
	require.Equal(t, &query.AdvanceView{Mode: "any_amount", RequiredPaise: 1}, b.orderRead(o).Advance)
}

// The advance rule counts money paid on the invoice by any route: a bill with no token on it, paid by an ordinary receipt.
func TestGateFacts_AdvanceCountsMoneyPaidOnTheInvoice(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	b.storePayment(1, func(p *commercepolicy.Payment) {
		p.AdvanceMode, p.AdvanceValue = commercepolicy.AdvanceFixed, 2_000
		p.DispatchGate = commercepolicy.DispatchGateAdvanceMet
	})
	lead := "77777777-7777-4777-8777-777777777777"
	// confirmed on a token of 3,000, which is cancelled once the order is billed
	o, token := b.heldTokenOn(b.newOrder(lead))
	o = b.reload(o, func(o *order.Order) error {
		return o.Confirm(order.ConfirmInput{Actor: b.actor, Now: nowUTC(), ReservationRequestID: "88888888-8888-4888-8888-888888888888",
			AdvanceRequiredPaise: 2_000, AdvancePaidPaise: 3_000})
	}, b.packed)
	inv := b.issue(o, nowUTC(), invoice.Issuer{MembershipID: b.actor})
	require.NoError(t, b.openReceivable(b.tx, o, inv))
	require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: token, Reason: "entered by mistake"}))
	require.False(t, b.gateFacts(o).DispatchGate().Met)

	_, err := b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, CustomerLeadID: lead, AmountPaise: 2_000, Method: string(payment.MethodUPI),
		Applications: []creditapplication.Line{toInvoice(inv, 2_000)}})
	require.NoError(t, err)

	got := b.gateFacts(o)
	require.Equal(t, int64(2_000), got.InvoicePaidPaise)
	require.True(t, got.DispatchGate().Met)
}

// The gate is judged under the customer's money lock (order lock, then money lock, as the confirm): a dispatch racing a
// receipt cancel waits for it and reads the money it left.
func TestStartDispatch_QueuesOnTheMoneyLockBehindAReceiptCancel(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	b.storePayment(1, func(p *commercepolicy.Payment) { p.DispatchGate = commercepolicy.DispatchGateFullPay })
	lead := "99999999-9999-4999-8999-999999999999"
	o, inv := b.invoicedAndOpen(lead)
	owed, found := b.receivable(inv)
	require.True(t, found)
	paid, err := b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor,
		Author: creditapplication.Author{MembershipID: b.actor}, CustomerLeadID: lead, AmountPaise: owed, Method: string(payment.MethodUPI),
		Applications: []creditapplication.Line{toInvoice(inv, owed)}})
	require.NoError(t, err)
	require.True(t, b.gateFacts(o).DispatchGate().Met)

	orders, requests := adapters.NewOrderRepository(b.pool, b.tx), adapters.NewDispatchRequestRepository(b.pool, b.tx)
	cmd := command.StartDispatchCommand{TenantID: b.tid, AttemptID: dispatchrequest.ID(uuid.NewString()), OrderID: o.ID(),
		ConsignmentNoteID: uuid.NewString(), RequestedBy: b.actor}
	start := command.NewStartDispatchHandler(b.tx, orders, requests, b.accounts(), adapters.NewGateFacts(b.pool, b.tx), adapters.NewOutboxEnqueuer(), nowUTC)
	queued, errCancel, errStart := pair(t, b, "%", func(uow pg.UnitOfWork) error {
		return b.cancelReceipt(uow).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
			Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: paid.ReceiptID, Reason: "entered by mistake"})
	}, func() error { return start.Handle(b.ctx, cmd) })
	requireQueuedNoDeadlock(t, queued, errCancel, errStart)

	row, err := requests.GetByID(b.ctx, b.tid, cmd.AttemptID)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.ReasonPaymentGateNotMet, row.Reason())
	require.Equal(t, order.StateInvoiced, b.reload(o).State())
}
