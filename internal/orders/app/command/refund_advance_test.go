package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund/advancerefundtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

func (b *creditBooks) refundAdvance(refunds *advancerefundtest.FakeRepository) command.RefundAdvanceHandler {
	return command.NewRefundAdvanceHandler(fakeUoW{}, b.money, b.receipts, refunds, b.numbers, fakeTerms{days: 30, offset: 330}, now,
		func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) })
}

func (b *creditBooks) reverseRefund(refunds *advancerefundtest.FakeRepository) command.ReverseAdvanceRefundHandler {
	return command.NewReverseAdvanceRefundHandler(fakeUoW{}, b.money, b.receipts, refunds, fakeTerms{days: 30, offset: 330}, now,
		func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) })
}

func (b *creditBooks) refundCmd(id receipt.ID, amount int64) command.RefundAdvanceCommand {
	return command.RefundAdvanceCommand{TenantID: b.tid, Author: b.author, ReceiptID: id, AmountPaise: amount, Method: string(payment.MethodNEFT),
		Reference: "UTR-R1", RefundedOn: day("2026-05-31")}
}

// onAccount4000 stores a receipt of 10,000 with 6,000 applied at entry: 4,000 on account.
func (b *creditBooks) onAccount4000(t *testing.T) *receipt.Receipt {
	t.Helper()
	return b.storedReceipt(t, b.lead, func(in *receipt.NewInput) { in.AppliedPaise = 6_000 })
}

// An advance refund pays back money on a receipt's account (RFD-0001): on account falls and refunded rises by it, under
// the customer's money lock. A held receipt holds no credit (its order keeps it whole); more than is on account is
// refused; a refused refund writes nothing and takes no number.
func TestRefundAdvance(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	refunds := advancerefundtest.NewFakeRepository()
	r := b.onAccount4000(t)

	res, err := b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(r.ID(), 2_500))
	require.NoError(t, err)
	id := res.RefundID
	require.Equal(t, "RFD-0001", res.Number)
	require.EqualValues(t, 1_500, r.OnAccountPaise())
	require.EqualValues(t, 2_500, r.RefundedPaise())
	require.Equal(t, []string{b.lead}, b.money.locked)
	got, err := refunds.GetByID(t.Context(), b.tid, id)
	require.NoError(t, err)
	require.Equal(t, r.ID(), got.ReceiptID())
	require.Equal(t, b.lead, got.CustomerLeadID())
	require.EqualValues(t, 2_500, got.AmountPaise())
	require.Equal(t, payment.MethodNEFT, got.Method())
	require.Equal(t, "UTR-R1", got.Reference())
	require.Equal(t, day("2026-05-31"), got.PaidOn())
	require.Equal(t, b.author, got.Author())

	_, err = b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(r.ID(), 1_501))
	require.ErrorIs(t, err, creditapplication.ErrExceedsCredit)

	held := b.storedReceipt(t, b.lead, func(in *receipt.NewInput) { in.OrderID = uuid.NewString() })
	held.HoldEarmark(now())
	_, err = b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(held.ID(), 1_000))
	require.ErrorIs(t, err, creditapplication.ErrSourceNotCredit)
	require.EqualValues(t, 10_000, held.OnAccountPaise())
	require.Len(t, refunds.Rows, 1, "the refused refunds wrote nothing")
	seq, err := b.numbers.Allocate(t.Context(), b.tid, documentnumber.KindRefund)
	require.NoError(t, err)
	require.EqualValues(t, 2, seq, "and took no number")
}

// The refund's day is a calendar day: after the business day is ErrFutureDate, before the money came is
// applied_before_document; both refused before any lock. No day is the business day.
func TestRefundAdvance_Dates(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	refunds := advancerefundtest.NewFakeRepository()
	r := b.onAccount4000(t)

	future := b.refundCmd(r.ID(), 100)
	future.RefundedOn = day("2026-06-02")
	_, err := b.refundAdvance(refunds).Handle(t.Context(), future)
	require.ErrorIs(t, err, command.ErrFutureDate)

	early := b.refundCmd(r.ID(), 100)
	early.RefundedOn = day("2026-05-19")
	_, err = b.refundAdvance(refunds).Handle(t.Context(), early)
	require.ErrorIs(t, err, creditapplication.ErrAppliedBeforeDocument)
	require.Empty(t, b.money.locked, "refused before any lock")

	same := b.refundCmd(r.ID(), 100)
	same.RefundedOn = day("2026-05-20")
	_, err = b.refundAdvance(refunds).Handle(t.Context(), same)
	require.NoError(t, err, "the day the money came")

	none := b.refundCmd(r.ID(), 100)
	none.RefundedOn = time.Time{}
	res, err := b.refundAdvance(refunds).Handle(t.Context(), none)
	require.NoError(t, err)
	require.Equal(t, businessDay, refunds.Rows[res.RefundID].PaidOn())

	bad := b.refundCmd(r.ID(), 100)
	bad.Method = string(payment.MethodOrderTransfer)
	_, err = b.refundAdvance(refunds).Handle(t.Context(), bad)
	require.ErrorIs(t, err, advancerefund.ErrInvalid)
}

// An advance refund paid by mistake is undone by a reversing row (ruling Q6), in the application reversal's shape: the
// receipt's money is on account again and refunded falls, one unnumbered row names the refund with the reason and the
// author; a second reversal is already_reversed; the reversal itself is not reversible.
func TestReverseAdvanceRefund(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	refunds := advancerefundtest.NewFakeRepository()
	r := b.storedReceipt(t, b.lead, func(in *receipt.NewInput) { in.AmountPaise = 4_000 })
	res, err := b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(r.ID(), 2_500))
	require.NoError(t, err)
	id := res.RefundID
	b.money.locked = nil

	got, err := b.reverseRefund(refunds).Handle(t.Context(), command.ReverseAdvanceRefundCommand{TenantID: b.tid, Author: b.author,
		AdvanceRefundID: id, Reason: "paid twice"})
	require.NoError(t, err)
	require.Equal(t, r.ID(), got)
	require.Equal(t, []string{b.lead}, b.money.locked)
	require.EqualValues(t, 4_000, r.OnAccountPaise())
	require.Zero(t, r.RefundedPaise())
	require.Len(t, refunds.Rows, 2)
	refund, err := refunds.GetByID(t.Context(), b.tid, id)
	require.NoError(t, err)
	rev, err := refunds.GetByID(t.Context(), b.tid, refund.ReversedByID())
	require.NoError(t, err)
	require.Equal(t, id, rev.ReversesID())
	require.Empty(t, rev.Number(), "a reversal has no number")
	require.Equal(t, "paid twice", rev.Reason())
	require.Equal(t, b.author, rev.Author())
	require.Equal(t, businessDay, rev.PaidOn())

	_, err = b.reverseRefund(refunds).Handle(t.Context(), command.ReverseAdvanceRefundCommand{TenantID: b.tid, Author: b.author,
		AdvanceRefundID: id, Reason: "again"})
	require.ErrorIs(t, err, advancerefund.ErrAlreadyReversed)
	_, err = b.reverseRefund(refunds).Handle(t.Context(), command.ReverseAdvanceRefundCommand{TenantID: b.tid, Author: b.author,
		AdvanceRefundID: rev.ID(), Reason: "undo"})
	require.ErrorIs(t, err, advancerefund.ErrNotReversible)
	b.money.locked = nil
	_, err = b.reverseRefund(refunds).Handle(t.Context(), command.ReverseAdvanceRefundCommand{TenantID: b.tid, Author: b.author,
		AdvanceRefundID: advancerefund.ID(uuid.NewString()), Reason: "x"})
	require.ErrorIs(t, err, advancerefund.ErrNotFound)
	require.Empty(t, b.money.locked, "not found before any lock")
	require.Len(t, refunds.Rows, 2)
	require.EqualValues(t, 4_000, r.OnAccountPaise())
}

// The reversal names the same receipt and amount as the refund it undoes.
func TestRefundAdvance_ReverseShape(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	refunds := advancerefundtest.NewFakeRepository()
	r := b.onAccount4000(t)
	res, err := b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(r.ID(), 1_200))
	require.NoError(t, err)
	id := res.RefundID
	_, err = b.reverseRefund(refunds).Handle(t.Context(), command.ReverseAdvanceRefundCommand{TenantID: b.tid, Author: b.author,
		AdvanceRefundID: id, Reason: "wrong customer"})
	require.NoError(t, err)
	refund := refunds.Rows[id]
	for _, row := range refunds.Rows {
		if row.ReversesID() == id {
			require.Equal(t, refund.ReceiptID(), row.ReceiptID())
			require.Equal(t, refund.AmountPaise(), row.AmountPaise())
			require.Equal(t, refund.CustomerLeadID(), row.CustomerLeadID())
			return
		}
	}
	t.Fatal("no reversal written")
}

// countingRefunds counts the rows a handler offers the advance refunds' repository.
type countingRefunds struct {
	advancerefund.Repository
	adds int
}

func (c *countingRefunds) Add(ctx context.Context, a *advancerefund.Refund) error {
	c.adds++
	return c.Repository.Add(ctx, a)
}

// Q6, as F7: a refund's reversal reads the refund again under the customer's money lock. Another reversal of it commits
// while this one waits for the lock: the re-read finds it reversed and refuses already_reversed before anything is
// written. The receipt has two refunds, so its own bound (never more back than was refunded) cannot catch a second
// give-back: only the re-read does.
func TestReverseAdvanceRefund_ReadsTheRefundAgainUnderTheLock(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	refunds := advancerefundtest.NewFakeRepository()
	r := b.onAccount4000(t)
	first, err := b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(r.ID(), 1_000))
	require.NoError(t, err)
	_, err = b.refundAdvance(refunds).Handle(t.Context(), b.refundCmd(r.ID(), 1_000))
	require.NoError(t, err)
	cmd := command.ReverseAdvanceRefundCommand{TenantID: b.tid, Author: b.author, AdvanceRefundID: first.RefundID, Reason: "paid twice"}
	counting := &countingRefunds{Repository: refunds}
	lock := &hookedLock{fakeMoneyLock: &fakeMoneyLock{}, then: func() {
		_, err := b.reverseRefund(refunds).Handle(t.Context(), cmd) // the racing reversal commits first
		require.NoError(t, err)
	}}

	_, err = command.NewReverseAdvanceRefundHandler(fakeUoW{}, lock, b.receipts, counting, fakeTerms{days: 30, offset: 330}, now,
		func() advancerefund.ID { return advancerefund.ID(uuid.NewString()) }).Handle(t.Context(), cmd)
	require.ErrorIs(t, err, advancerefund.ErrAlreadyReversed)
	require.Zero(t, counting.adds, "refused on the re-read, before the unique key could answer")
	require.EqualValues(t, 1_000, r.RefundedPaise(), "the money came back once")
	require.EqualValues(t, 3_000, r.OnAccountPaise())
}
