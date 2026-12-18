package command_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque/chequetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// cancelOrderHandler is the order cancel over the rig: the order's lock (the fake repository), then the customer's
// money lock, the rig's order money and the company's business day (2026-06-01 at +05:30).
func (r *cancelRig) cancelOrderHandler() command.CancelOrderHandler {
	return command.NewCancelOrderHandler(fakeUoW{}, r.orders, r.tokenRig.money, r.money, fakeTerms{days: 30, offset: 330}, now)
}

// cancelOrderCmd cancels the rig's order by its member, with the money choice and refund instruction given.
func (r *cancelRig) cancelOrderCmd(money order.MoneyChoice, refund *order.RefundInstruction) command.CancelOrderCommand {
	return command.CancelOrderCommand{TenantID: r.tid, OrderID: r.orderID, Reason: "customer withdrew", CancelledByMembership: r.by,
		Money: money, Refund: refund, CanRefund: true}
}

// requireNotCancelled is the rig's order left as it was by a refused cancel.
func (r *cancelRig) requireNotCancelled(t *testing.T, state order.State) {
	t.Helper()
	got := r.order(t)
	require.Equal(t, state, got.State(), "a refused cancel moves nothing")
	require.Empty(t, got.PullEvents())
}

// Spec "Cancelling with money on it" (owner 2026-12-15): money on the order and no choice is refused, the money named
// (422 errors.money = required); an order with nothing on it cancels without one. The check runs under the order's lock
// and then the customer's money lock (R1), so the money read and the cancel are one step.
func TestCancelOrder_MoneyChoiceRequiredWhenMoneyIsOnIt(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	r.heldToken(t, 30_000)
	err := r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd("", nil))
	requireFieldError(t, err, "money", "required")
	require.ErrorIs(t, err, order.ErrMoneyChoiceRequired)
	r.requireNotCancelled(t, order.StateTokenPaid)
	require.Equal(t, []string{r.lead}, r.tokenRig.money.locked[len(r.tokenRig.money.locked)-1:], "the customer's money lock is taken for the read")

	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil)))
	got := r.order(t)
	require.Equal(t, order.StateCancelled, got.State())
	require.Equal(t, order.MoneyKeepAsAdvance, got.CancelMoney())

	bare := newCancelRig(t)
	require.NoError(t, bare.cancelOrderHandler().Handle(t.Context(), bare.cancelOrderCmd("", nil)), "nothing on the order: no choice needed")
	require.Equal(t, order.StateCancelled, bare.order(t).State())
}

// F2: an invoiced order whose token was applied to its bill still has the token's money in it; the cancellation note
// frees it, so the person is asked about it. Invoice 100,000, token 30,000 applied (outstanding 70,000): the cancel
// without a choice is refused.
func TestCancelOrder_InvoicedAndPartlyPaidAsksForTheMoney(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	r.heldToken(t, 30_000)
	r.openReceivable(t, r.issue(t, invoice.Issuer{MembershipID: r.by}))
	inv := invoice.ID(r.order(t).InvoiceID())
	require.EqualValues(t, 70_000, r.outstanding(t, inv), "the token paid 30,000 of the bill")
	err := r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd("", nil))
	requireFieldError(t, err, "money", "required")
	r.requireNotCancelled(t, order.StateInvoiced)
}

// F3b: a cheque allocated to the order still in hand (or deposited) is money coming; the cancel refuses it, listing the
// cheques (409 order_has_cheques_in_hand), so the person hands it back or re-allocates it first. Nothing moves.
func TestCancelOrder_RefusesChequesInHand(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	cheque := order.ChequeRef{ID: uuid.NewString(), Number: "000123", AmountPaise: 5_000, Status: "in_hand"}
	r.money.inHand = []order.ChequeRef{cheque}
	err := r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil))
	var inHand *order.ChequesInHandError
	require.ErrorAs(t, err, &inHand)
	require.Equal(t, []order.ChequeRef{cheque}, inHand.Cheques)
	r.requireNotCancelled(t, order.StateQuotationApproved)
}

// F18: a refund is never dated before the money it pays back came in: the token was received on 2026-05-31, a refund
// on 2026-05-30 is errors["refund.refunded_on"] = before_money; on the 31st it cancels. The refund's input is checked
// before any lock: a day after the business day is date_in_future, a method the payments do not know is invalid, and a
// caller who may not record payments is 403.
func TestCancelOrder_RefundDatedBeforeTheMoney(t *testing.T) {
	t.Parallel()
	refund := func(on string, method payment.Method) *order.RefundInstruction {
		return &order.RefundInstruction{Method: string(method), Reference: "UTR-9", RefundedOn: day(on)}
	}
	r := newCancelRig(t)
	r.heldToken(t, 30_000)
	locks := len(r.tokenRig.money.locked)
	requireFieldError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund("2026-06-02", payment.MethodNEFT))),
		"refund.refunded_on", "date_in_future")
	requireFieldError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund("2026-05-31", "barter"))),
		"refund.method", "invalid")
	requireFieldError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, nil)), "refund", "required")
	noRight := r.cancelOrderCmd(order.MoneyRefund, refund("2026-05-31", payment.MethodNEFT))
	noRight.CanRefund = false
	require.ErrorIs(t, r.cancelOrderHandler().Handle(t.Context(), noRight), command.ErrRefundNotPermitted)
	noReason := r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil)
	noReason.Reason = "  "
	require.ErrorIs(t, r.cancelOrderHandler().Handle(t.Context(), noReason), order.ErrInvalid, "the reason is checked first")
	require.Len(t, r.tokenRig.money.locked, locks, "the input's refusals take no lock")

	err := r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund("2026-05-30", payment.MethodNEFT)))
	requireFieldError(t, err, "refund.refunded_on", "before_money")
	r.requireNotCancelled(t, order.StateTokenPaid)

	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund("2026-05-31", payment.MethodNEFT))))
	require.Equal(t, order.MoneyRefund, r.order(t).CancelMoney())
}

// fixedFacts is an order money read that answers the facts given.
type fixedFacts struct{ facts order.MoneyFacts }

func (f fixedFacts) GetOrderMoneyFacts(context.Context, tenant.ID, string, string) (order.MoneyFacts, error) {
	return f.facts, nil
}

func (fixedFacts) ListChequesInHandForOrder(context.Context, tenant.ID, string) ([]order.ChequeRef, error) {
	return nil, nil
}

func (fixedFacts) PaymentReferenceTaken(context.Context, tenant.ID, string) (bool, error) {
	return false, nil
}

func (fixedFacts) ChequeReturnedSincePaise(context.Context, tenant.ID, string, time.Time) (int64, error) {
	return 0, nil
}

// Spec "Refunds": a refund on an order is capped, under the customer's money lock, at its invoice's credit not yet
// applied (its negative outstanding), or, never invoiced, at its money paid (net payments): one credit is never both
// refunded and applied. More is exceeds_credit; an invoice whose receivable has not opened yet is receivable_opening
// (F4, try again).
func TestRefund_CappedAtTheInvoicesUnappliedCredit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		facts order.MoneyFacts
		cap   int64
	}{
		{"an invoice at -2,000", order.MoneyFacts{Invoiced: true, ReceivableOpen: true, OutstandingPaise: -2_000, NetPaymentsPaise: 90_000}, 2_000},
		{"no invoice, 5,000 paid", order.MoneyFacts{NetPaymentsPaise: 5_000}, 5_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			payments := paymenttest.NewFakeRepository()
			h := command.NewRecordPaymentHandler(fakeUoW{}, r.tokenRig.money, r.orders, payments, fixedFacts{tc.facts}, now, fakeTerms{days: 30},
				func() payment.ID { return payment.ID(uuid.NewString()) })
			refund := func(amount int64) error {
				_, err := h.Handle(t.Context(), command.RecordPaymentCommand{TenantID: r.tid, OrderID: r.orderID, Kind: string(payment.KindRefund),
					Method: string(payment.MethodNEFT), AmountPaise: amount, RecordedByMembership: r.by})
				return err
			}
			require.ErrorIs(t, refund(tc.cap+1), creditapplication.ErrExceedsCredit)
			require.NoError(t, refund(tc.cap))
			got, err := payments.ListByOrder(t.Context(), r.tid, r.orderID)
			require.NoError(t, err)
			require.Len(t, got, 1, "the refused refund wrote nothing")
		})
	}
	r := newCancelRig(t)
	h := command.NewRecordPaymentHandler(fakeUoW{}, r.tokenRig.money, r.orders, paymenttest.NewFakeRepository(),
		fixedFacts{order.MoneyFacts{Invoiced: true, NetPaymentsPaise: 5_000}}, now, fakeTerms{days: 30}, func() payment.ID { return payment.ID(uuid.NewString()) })
	_, err := h.Handle(t.Context(), command.RecordPaymentCommand{TenantID: r.tid, OrderID: r.orderID, Kind: string(payment.KindRefund),
		Method: string(payment.MethodNEFT), AmountPaise: 1, RecordedByMembership: r.by})
	require.ErrorIs(t, err, receivable.ErrOpening)
}

// Task 10 (the settlement settles the money the person was asked about): a token receipt reads its order unlocked,
// then waits for the customer's money lock, which an order cancel holds (O then P). The cancel commits first; the
// receipt reads the order again under P and is refused (order_not_awaiting_token), so no receipt lands pending on an
// order cancelled without it: the cancel's settlement never meets money nobody was asked about.
func TestRecordReceipt_ATokenForAnOrderCancelledWhileItWaitedIsRefused(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	lock := &hookedLock{fakeMoneyLock: r.tokenRig.money, then: func() {
		r.step(t, func(o *order.Order) error { return o.Cancel("customer withdrew", "", nil, r.by, "", now()) })
	}}
	h := command.NewRecordReceiptHandler(fakeUoW{}, lock, r.orders, r.receipts, r.apps, r.ledger, r.numbers, fakeTerms{days: 30, offset: 330}, now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
	_, err := h.Handle(t.Context(), r.tokenCmd(30_000))
	require.ErrorIs(t, err, order.ErrNotAwaitingToken)
	require.Empty(t, r.receipts.Receipts, "no receipt lands on the cancelled order")
}

// F3b holds against a cheque logged in the race window: a cheque (or a series) reads its orders, then waits for the
// customer's money lock, which an order cancel holds (O then P). The cancel commits first, finding no cheque in hand;
// the cheque's orders are read again under P, the cancelled order refuses it (ErrAllocationOrder), and no cheque is
// left in hand for an order cancelled without it.
func TestRecordCheque_AnOrderCancelledWhileItWaitedIsRefused(t *testing.T) {
	t.Parallel()
	for _, series := range []bool{false, true} {
		r := newChequeRig(t)
		adds := &countingChequeAdds{FakeRepository: r.cheques}
		lock := &hookedLock{fakeMoneyLock: &fakeMoneyLock{}, then: func() {
			require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
				return true, o.Cancel("customer withdrew", "", nil, r.actor, "", now())
			}))
		}}
		alloc := command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: 60_000}
		var err error
		if series {
			_, err = command.NewRecordChequeSeriesHandler(fakeUoW{}, lock, adds, r.orders, terms30(), r.clock(),
				func() cheque.ID { return cheque.ID(uuid.NewString()) }).Handle(t.Context(), command.RecordChequeSeriesCommand{TenantID: r.tid,
				CustomerLeadID: r.lead, DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", By: r.actor,
				Cheques: []command.SeriesCheque{{Number: "004521", AmountPaise: 60_000, ChequeDate: r.today, Allocations: []command.AllocationInput{alloc}}}})
		} else {
			_, err = command.NewRecordChequeHandler(fakeUoW{}, lock, adds, r.orders, terms30(), r.clock(),
				func() cheque.ID { return cheque.ID(uuid.NewString()) }).Handle(t.Context(), r.newCmd("004521", alloc))
		}
		require.ErrorIs(t, err, command.ErrAllocationOrder, "series=%v", series)
		require.Zero(t, adds.n, "series=%v: no cheque in hand for the cancelled order", series)
	}
}

// countingChequeAdds counts the cheques written.
type countingChequeAdds struct {
	*chequetest.FakeRepository
	n int
}

func (c *countingChequeAdds) Add(ctx context.Context, x *cheque.Cheque) error {
	c.n++
	return c.FakeRepository.Add(ctx, x)
}

// Ruling C2: a refund payment's reference is the company's once among its payments (uq_orders_payments_external_reference),
// so a refund by a reference another payment already has could only fail in the settlement. The cancel reads it before
// any lock and refuses (409 payment_duplicate_reference), trimmed as the payment stores it, and writes nothing; a
// refund with no reference is not read.
func TestCancelOrder_RefusesARefundReferenceAnotherPaymentHas(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	r.heldToken(t, 30_000)
	r.money.taken = map[string]bool{"UTR-TAKEN": true}
	locks := len(r.tokenRig.money.locked)
	refund := func(reference string) *order.RefundInstruction {
		return &order.RefundInstruction{Method: string(payment.MethodNEFT), Reference: reference, RefundedOn: day("2026-05-31")}
	}
	err := r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund("  UTR-TAKEN ")))
	require.ErrorIs(t, err, payment.ErrAlreadyExistsForExternalReference)
	require.Len(t, r.tokenRig.money.locked, locks, "refused from an unlocked read, before any lock")
	r.requireNotCancelled(t, order.StateTokenPaid)

	reads := r.money.referenceReads
	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund(""))))
	require.Equal(t, reads, r.money.referenceReads, "no reference, nothing to read")
	require.Equal(t, order.StateCancelled, r.order(t).State())
}

// I2: the refund's reference is checked at the cancel by the rule its refund payment and advance refund apply (trimmed,
// at most 100 characters, no NUL), before any read or lock, so no settlement can fail on a reference the cancel took:
// errors["refund.reference"] too_long or invalid_characters. 100 characters (multibyte too) go through.
func TestCancelOrder_RefundReferenceIsCheckedAsThePaymentChecksIt(t *testing.T) {
	t.Parallel()
	refund := func(reference string) *order.RefundInstruction {
		return &order.RefundInstruction{Method: string(payment.MethodNEFT), Reference: reference, RefundedOn: day("2026-05-31")}
	}
	r := newCancelRig(t)
	r.heldToken(t, 30_000)
	locks := len(r.tokenRig.money.locked)
	requireFieldError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund(strings.Repeat("r", 101)))),
		"refund.reference", "too_long")
	requireFieldError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund("UTR\x00-1"))),
		"refund.reference", "invalid_characters")
	require.Zero(t, r.money.referenceReads, "refused on the input alone")
	require.Len(t, r.tokenRig.money.locked, locks, "the input's refusals take no lock")
	r.requireNotCancelled(t, order.StateTokenPaid)

	require.NoError(t, r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyRefund, refund(" "+strings.Repeat("é", 100)+" "))))
	require.Equal(t, strings.Repeat("é", 100), lastCancelled(t, r).Refund.Reference, "trimmed, as the payment stores it")
}

// F4 at the cancel (M4): an invoiced order whose receivable has not opened yet (the invoice's event is on its way) has no
// balance to settle on, so the money the person would be asked about is not known: the cancel refuses (409
// receivable_opening, try again), as the refund route does, and writes nothing.
func TestCancelOrder_RefusedWhileTheInvoicesReceivableOpens(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	r.heldToken(t, 30_000)
	r.issue(t, invoice.Issuer{MembershipID: r.by})
	err := r.cancelOrderHandler().Handle(t.Context(), r.cancelOrderCmd(order.MoneyKeepAsAdvance, nil))
	require.ErrorIs(t, err, receivable.ErrOpening)
	r.requireNotCancelled(t, order.StateInvoiced)
}
