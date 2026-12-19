package command_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// withAdvance is rules whose company asks for an advance of mode and value before a confirm.
func withAdvance(rules fakeRules, mode string, value int64) fakeRules {
	rules.advance = commercepolicy.Payment{AdvanceMode: mode, AdvanceValue: value}
	return rules
}

// confirm runs the rig's confirm under rules; mod changes the command (nil = as is). The order is 100,000 paise.
func (r *tokenRig) confirm(t *testing.T, rules fakeRules, exposure *customeraccounttest.FakeExposure, mod func(*command.ConfirmOrderCommand)) error {
	t.Helper()
	payments := paymenttest.NewFakeRepository()
	h := command.NewConfirmOrderHandler(fakeUoW{}, r.orders, quotationtest.NewFakeRepository(), payments, r.receipts,
		bookTokens{receipts: r.receipts, payments: payments}, &fakeEnqueuer{}, customeraccounttest.NewFakeRepository(),
		exposure, rules, now, uuid.NewString)
	cmd := command.ConfirmOrderCommand{TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by}
	if mod != nil {
		mod(&cmd)
	}
	_, err := h.Handle(t.Context(), cmd)
	return err
}

// token holds a receipt of amount as the rig order's token.
func (r *tokenRig) token(t *testing.T, amount int64) {
	t.Helper()
	heldToken(t, r.orders, r.receipts, r.tid, r.orderID, r.by, amount)
}

func overriding(reason string, permitted bool) func(*command.ConfirmOrderCommand) {
	return func(c *command.ConfirmOrderCommand) { c.OverrideReason, c.CanOverride = reason, permitted }
}

func requireNotMet(t *testing.T, err error, required, paid int64) {
	t.Helper()
	var short *order.AdvanceNotMetError
	require.ErrorAs(t, err, &short)
	require.Equal(t, order.AdvanceNotMetError{RequiredPaise: required, PaidPaise: paid}, *short)
}

// A company that asks no advance confirms straight from quotation approved, under the credit gate on the whole total.
func TestConfirmOrder_CreditSaleConfirmsWithoutAToken(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	rules := withAdvance(creditOn(99_999, "block"), commercepolicy.AdvanceNone, 0)
	var hold *command.CreditHoldError
	require.ErrorAs(t, r.confirm(t, rules, customeraccounttest.NewFakeExposure(), nil), &hold)

	rules = withAdvance(creditOn(100_000, "block"), commercepolicy.AdvanceNone, 0)
	require.NoError(t, r.confirm(t, rules, customeraccounttest.NewFakeExposure(), nil))
	o := r.order(t)
	require.Equal(t, order.StateConfirmed, o.State())
	require.NotNil(t, o.AdvanceRequiredPaise())
	require.Zero(t, *o.AdvanceRequiredPaise())
	require.False(t, o.AdvanceWaived())
	require.NotNil(t, o.CreditTermsDays())
}

func TestConfirmOrder_PercentModeNeedsTheAdvance(t *testing.T) {
	t.Parallel()
	rules := withAdvance(creditOff(), commercepolicy.AdvancePercent, 2500)
	exposure := customeraccounttest.NewFakeExposure()

	r := newTokenRig(t)
	requireNotMet(t, r.confirm(t, rules, exposure, nil), 25_000, 0)
	require.Equal(t, order.StateQuotationApproved, r.order(t).State())

	r.token(t, 25_000)
	require.NoError(t, r.confirm(t, rules, exposure, nil))
	require.EqualValues(t, 25_000, *r.order(t).AdvanceRequiredPaise())

	short := newTokenRig(t)
	short.token(t, 20_000)
	requireNotMet(t, short.confirm(t, rules, exposure, nil), 25_000, 20_000)
	require.Equal(t, order.StateTokenPaid, short.order(t).State())
}

func TestConfirmOrder_AnyAmountKeepsTodaysRule(t *testing.T) {
	t.Parallel()
	rules := withAdvance(creditOff(), commercepolicy.AdvanceAnyAmount, 0)
	exposure := customeraccounttest.NewFakeExposure()
	r := newTokenRig(t)
	requireNotMet(t, r.confirm(t, rules, exposure, nil), 1, 0)
	r.token(t, 100)
	require.NoError(t, r.confirm(t, rules, exposure, nil))
}

func TestConfirmOrder_OverrideWaivesAdvanceAndHold(t *testing.T) {
	t.Parallel()
	rules := withAdvance(creditOn(1, "block"), commercepolicy.AdvanceFixed, 50_000)
	exposure := customeraccounttest.NewFakeExposure()
	r := newTokenRig(t)
	require.ErrorIs(t, r.confirm(t, rules, exposure, overriding("please", false)), command.ErrCreditOverrideDenied)
	require.Equal(t, order.StateQuotationApproved, r.order(t).State())

	require.NoError(t, r.confirm(t, rules, exposure, overriding("owner approved", true)))
	o := r.order(t)
	require.Equal(t, order.StateConfirmed, o.State())
	require.True(t, o.AdvanceWaived())
	_, reason, at := o.CreditOverride()
	require.Equal(t, "owner approved", reason)
	require.NotNil(t, at)
}

func TestConfirmOrder_AReasonWithNothingShortIsIgnored(t *testing.T) {
	t.Parallel()
	rules := withAdvance(creditOff(), commercepolicy.AdvanceFixed, 25_000)
	r := newTokenRig(t)
	r.token(t, 25_000)
	require.NoError(t, r.confirm(t, rules, customeraccounttest.NewFakeExposure(), overriding("just in case", true)))
	o := r.order(t)
	require.False(t, o.AdvanceWaived())
	_, reason, at := o.CreditOverride()
	require.Empty(t, reason)
	require.Nil(t, at)
}

func TestConfirmOrder_OnlyTheAdvanceShortRecordsOneOverride(t *testing.T) {
	t.Parallel()
	rules := withAdvance(creditOff(), commercepolicy.AdvanceFixed, 25_000)
	r := newTokenRig(t)
	require.NoError(t, r.confirm(t, rules, customeraccounttest.NewFakeExposure(), overriding("trusted", true)))
	o := r.order(t)
	require.True(t, o.AdvanceWaived())
	_, reason, _ := o.CreditOverride()
	require.Equal(t, "trusted", reason)
}

func TestConfirmOrder_CreditHoldStillStopsACreditSale(t *testing.T) {
	t.Parallel()
	exposure := customeraccounttest.NewFakeExposure()
	r := newTokenRig(t)
	exposure.ByLead[r.lead] = customeraccount.Exposure{ReceivablePaise: 10, OverduePaise: 10}
	var hold *command.CreditHoldError
	require.ErrorAs(t, r.confirm(t, withAdvance(creditOn(0, "block"), commercepolicy.AdvanceNone, 0), exposure, nil), &hold)
	require.Equal(t, []customeraccount.Reason{customeraccount.ReasonOverdue}, hold.Reasons)
	require.Equal(t, order.StateQuotationApproved, r.order(t).State())
}

// Only money that still pays the token counts as advance.
func TestAdvancePaid_CountsOnlyALiveToken(t *testing.T) {
	t.Parallel()
	rules := withAdvance(creditOff(), commercepolicy.AdvanceFixed, 60_000)
	exposure := customeraccounttest.NewFakeExposure()
	for _, c := range []struct {
		name string
		take func(*receipt.Receipt)
		paid int64
	}{
		{"held", func(*receipt.Receipt) {}, 25_000},
		{"released", func(rc *receipt.Receipt) { rc.ReleaseEarmark(receipt.ReleaseOrderCancelled, now()) }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newTokenRig(t)
			r.token(t, 25_000)
			ref, ok := r.order(t).TokenRef()
			require.True(t, ok)
			c.take(r.receipts.Receipts[receipt.ID(ref.ID)])
			requireNotMet(t, r.confirm(t, rules, exposure, nil), 60_000, c.paid)
		})
	}

	t.Run("bounced cheque line", func(t *testing.T) {
		t.Parallel()
		r := newTokenRig(t)
		payments := paymenttest.NewFakeRepository()
		cheque := uuid.NewString()
		ref := order.TokenRef{Kind: order.TokenChequePayment, ID: r.chequeLine(t, payments, payment.KindFull, cheque).String()}
		books := bookTokens{receipts: r.receipts, payments: payments}
		live, err := books.LiveTokenPaise(t.Context(), r.tid, ref)
		require.NoError(t, err)
		require.EqualValues(t, 25_000, live)
		r.chequeLine(t, payments, payment.KindChequeReturn, cheque)
		live, err = books.LiveTokenPaise(t.Context(), r.tid, ref)
		require.NoError(t, err)
		require.Zero(t, live)
	})
}

func TestRecordReceipt_TokenBelowTheAdvanceIsRefused(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	terms := fakeTerms{days: 30, offset: 330, advance: commercepolicy.Payment{AdvanceMode: commercepolicy.AdvanceFixed, AdvanceValue: 50_000}}
	h := command.NewRecordReceiptHandler(fakeUoW{}, r.money, r.orders, r.receipts, r.apps, r.ledger, r.numbers, terms, now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })

	_, err := h.Handle(t.Context(), r.tokenCmd(40_000))
	var below *receipt.BelowAdvanceError
	require.ErrorAs(t, err, &below)
	require.EqualValues(t, 50_000, below.RequiredPaise)
	require.Empty(t, r.receipts.Receipts, "nothing is written")

	res, err := h.Handle(t.Context(), r.tokenCmd(50_000))
	require.NoError(t, err)
	require.Equal(t, "RCT-0001", res.Number, "the refusal took no number")

	plain := r.tokenCmd(100)
	plain.OrderID = ""
	_, err = h.Handle(t.Context(), plain)
	require.NoError(t, err, "a receipt that is no token is never judged")
}

// partialAfterLock is a token whose live money shrinks once the confirm holds the customer's money lock.
type partialAfterLock struct {
	*customeraccounttest.FakeExposure
	locked bool
	after  int64
}

func (p *partialAfterLock) LockMoney(ctx context.Context, tid tenant.ID, lead string) error {
	p.locked = true
	return p.FakeExposure.LockMoney(ctx, tid, lead)
}

func (p *partialAfterLock) LiveTokenPaise(context.Context, tenant.ID, order.TokenRef) (int64, error) {
	if p.locked {
		return p.after, nil
	}
	return 25_000, nil
}

// The advance is judged on the token money as it stands under the customer's money lock, not on an earlier read.
func TestConfirmOrder_MeasuresTheAdvanceUnderTheMoneyLock(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	r.token(t, 25_000)
	money := &partialAfterLock{FakeExposure: customeraccounttest.NewFakeExposure(), after: 10_000}
	h := command.NewConfirmOrderHandler(fakeUoW{}, r.orders, quotationtest.NewFakeRepository(), paymenttest.NewFakeRepository(), r.receipts,
		money, &fakeEnqueuer{}, customeraccounttest.NewFakeRepository(), money, withAdvance(creditOff(), commercepolicy.AdvancePercent, 2500), now, uuid.NewString)

	_, err := h.Handle(t.Context(), command.ConfirmOrderCommand{TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by})
	requireNotMet(t, err, 25_000, 10_000)
}

// The advance rules are read again under the money lock, so a token receipt that queued behind a raised advance is
// refused.
func TestRecordReceipt_TokenIsJudgedAgainUnderTheMoneyLock(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	terms := &fakeTerms{days: 30, offset: 330, advance: commercepolicy.Payment{AdvanceMode: commercepolicy.AdvanceFixed, AdvanceValue: 30_000}}
	lock := &hookedLock{fakeMoneyLock: r.money, then: func() { terms.advance.AdvanceValue = 50_000 }}
	h := command.NewRecordReceiptHandler(fakeUoW{}, lock, r.orders, r.receipts, r.apps, r.ledger, r.numbers, terms, now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })

	_, err := h.Handle(t.Context(), r.tokenCmd(40_000))
	var below *receipt.BelowAdvanceError
	require.ErrorAs(t, err, &below)
	require.EqualValues(t, 50_000, below.RequiredPaise)
	require.Empty(t, r.receipts.Receipts, "nothing is written")
}
