package command_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque/chequetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// rigMoney is the rig's order money over its fakes ([command.OrderMoneyReader]): the order's state and invoice, the
// invoice's receivable as the token ledger keeps it, the receipts still earmarked to it, and the cheque money the test
// puts on it (cleared: Paid, at PaidAt; in hand or deposited: InHand).
type rigMoney struct {
	r      *tokenRig
	paid   int64
	paidAt time.Time
	inHand []order.ChequeRef
	reads  int
	// taken are the payment references the company's payments have
	taken map[string]bool
	// referenceReads counts the reads of a refund's reference
	referenceReads int
	// returned is the cheque money returned on an order since a moment, by order id; returnsAsked the (order, since) asked
	returned     map[string]int64
	returnsAsked []string
}

func (m *rigMoney) GetOrderMoneyFacts(ctx context.Context, tid tenancy.ID, orderID, except string) (order.MoneyFacts, error) {
	m.reads++
	o, err := m.r.orders.GetByID(ctx, tid, order.ID(orderID))
	if err != nil {
		return order.MoneyFacts{}, err
	}
	f := order.MoneyFacts{State: o.State(), Invoiced: o.InvoiceID() != "", NetPaymentsPaise: m.paid, NewestPaymentAt: m.paidAt}
	if f.Invoiced && m.r.ledger.open[o.InvoiceID()] {
		inv, err := m.r.invoices.GetByID(ctx, tid, invoice.ID(o.InvoiceID()))
		if err != nil {
			return order.MoneyFacts{}, err
		}
		f.ReceivableOpen, f.BilledPaise = true, inv.GrandTotalPaise()
		f.OutstandingPaise = inv.GrandTotalPaise() - m.r.ledger.paid[o.InvoiceID()] - m.r.ledger.appliedTo(o.InvoiceID())
	}
	for _, rc := range m.r.receipts.Receipts {
		earmarked := rc.Earmark() == receipt.EarmarkPending || rc.Earmark() == receipt.EarmarkHeld
		if rc.OrderID() == orderID && earmarked && !rc.IsCancelled() && rc.ID().String() != except {
			f.EarmarkedPaise += rc.AmountPaise()
			if rc.ReceivedOn().After(f.NewestEarmarkedOn) {
				f.NewestEarmarkedOn = rc.ReceivedOn()
			}
		}
	}
	return f, nil
}

func (m *rigMoney) ListChequesInHandForOrder(context.Context, tenancy.ID, string) ([]order.ChequeRef, error) {
	return m.inHand, nil
}

func (m *rigMoney) PaymentReferenceTaken(_ context.Context, _ tenancy.ID, reference string) (bool, error) {
	m.referenceReads++
	return m.taken[reference], nil
}

func (m *rigMoney) ChequeReturnedSincePaise(_ context.Context, _ tenancy.ID, orderID string, since time.Time) (int64, error) {
	m.returnsAsked = append(m.returnsAsked, orderID+"@"+since.UTC().Format(time.RFC3339))
	return m.returned[orderID], nil
}

// cancelRig is the token rig with both steps of a receipt's cancel: the money side (P) and the order's step (O, and P
// for cancel_order), and the order step's ledger.
type cancelRig struct {
	*tokenRig
	money   *rigMoney
	effects *receipteffecttest.FakeRepository
	// operator is LeadKart's operator person, for an operator's cancel
	operator string
}

func newCancelRig(t *testing.T) *cancelRig {
	t.Helper()
	r := &cancelRig{tokenRig: newTokenRig(t), effects: receipteffecttest.NewFakeRepository(), operator: uuid.NewString()}
	r.money = &rigMoney{r: r.tokenRig}
	return r
}

func (r *cancelRig) cancelHandler() command.CancelReceiptHandler {
	return r.cancelHandlerWith(r.tokenRig.money)
}

// cancelHandlerWith is the money side of a cancel taking the customer's money lock through lock.
func (r *cancelRig) cancelHandlerWith(lock command.MoneyLocker) command.CancelReceiptHandler {
	return command.NewCancelReceiptHandler(fakeUoW{}, lock, r.orders, r.receipts, r.apps, r.balances, r.money, fakeTerms{days: 30, offset: 330}, now,
		func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
}

func (r *cancelRig) applyHandler() command.ApplyReceiptCancelHandler {
	return command.NewApplyReceiptCancelHandler(fakeUoW{}, r.orders, r.effects, r.tokenRig.money, r.money, now, uuid.NewString)
}

// cancelCmd cancels the receipt by the rig's member with the choice for its order.
func (r *cancelRig) cancelCmd(id receipt.ID, choice receipt.OrderChoice) command.CancelReceiptCommand {
	return command.CancelReceiptCommand{TenantID: r.tid, By: r.by, Author: creditapplication.Author{MembershipID: r.by}, ReceiptID: id,
		Reason: "entered by mistake", Order: choice, CanRefund: true}
}

// heldToken records a token of amount for the rig's order and has the order take it (token_paid, held).
func (r *cancelRig) heldToken(t *testing.T, amount int64) receipt.ID {
	t.Helper()
	id := r.record(t, amount)
	r.accept(t, id)
	r.hold(t, id)
	require.Equal(t, receipt.EarmarkHeld, r.receipt(t, id).Earmark())
	return id
}

// step moves the rig's order by one of its own transitions.
func (r *cancelRig) step(t *testing.T, move func(o *order.Order) error) {
	t.Helper()
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) { return true, move(o) }))
}

func (r *cancelRig) confirm(t *testing.T) {
	t.Helper()
	r.step(t, func(o *order.Order) error {
		return o.Confirm(order.ConfirmInput{Actor: r.by, Now: now(), ReservationRequestID: uuid.NewString()})
	})
}

func (r *cancelRig) pack(t *testing.T) {
	t.Helper()
	r.step(t, func(o *order.Order) error { return ordertest.Pack(o, r.by, now()) })
}

// cancelled is the receipt's cancelled event the money side drained (the one of its cancel).
func (r *cancelRig) cancelled(t *testing.T, id receipt.ID) receipt.Cancelled {
	t.Helper()
	for _, e := range r.receipts.Events {
		if c, ok := e.(receipt.Cancelled); ok && c.ReceiptID == id {
			return c
		}
	}
	t.Fatalf("receipt %s has no cancelled event", id)
	return receipt.Cancelled{}
}

// deliver runs the order's step on the receipt's cancelled event, as the receipt_cancelled subscriber does.
func (r *cancelRig) deliver(t *testing.T, c receipt.Cancelled) {
	t.Helper()
	require.NoError(t, r.applyHandler().Handle(t.Context(), command.ApplyReceiptCancelCommand{TenantID: r.tid, OrderID: order.ID(c.OrderID),
		ReceiptID: c.ReceiptID, Reason: c.Reason, By: c.Actor, OperatorPersonID: c.By.OperatorPersonID, ForOrder: c.ForOrder}))
}

func (r *cancelRig) effect(t *testing.T, id receipt.ID) *receipteffect.Effect {
	t.Helper()
	e, err := r.effects.GetByID(t.Context(), r.tid, receipteffect.ID(id))
	require.NoError(t, err)
	return e
}

// requireFieldError is a *command.FieldError on field for reason.
func requireFieldError(t *testing.T, err error, field, reason string) {
	t.Helper()
	var fe *command.FieldError
	require.ErrorAs(t, err, &fe, "want errors[%s] = [%s], got %v", field, reason, err)
	require.Equal(t, field, fe.Field)
	require.Equal(t, reason, fe.Reason)
}

// Every row of the spec's table ("Cancelling with money on it", F10): what the person may choose for the order follows
// the receipt's earmark and the order's state, read before any lock. A receipt of no order (or one its order released)
// takes no choice (422 errors.order not_allowed); a held token on a token_paid order chooses back to quotation or
// cancel_order, on a confirmed or packed one also keep, and a missing choice is required; past packed, or once applied,
// no choice is left (409 order_choice_not_allowed); a pending token cannot be cancelled yet (409 receipt_token_pending).
// A refusal writes nothing and takes no lock.
func TestCancelReceipt_ChoiceTable(t *testing.T) {
	t.Parallel()
	type setup func(t *testing.T, r *cancelRig) receipt.ID
	plain := func(t *testing.T, r *cancelRig) receipt.ID { return r.storedReceipt(t, r.lead, nil).ID() }
	held := func(states ...func(*testing.T, *cancelRig)) setup {
		return func(t *testing.T, r *cancelRig) receipt.ID {
			id := r.heldToken(t, 30_000)
			for _, s := range states {
				s(t, r)
			}
			return id
		}
	}
	confirmed := func(t *testing.T, r *cancelRig) { r.confirm(t) }
	packed := func(t *testing.T, r *cancelRig) { r.pack(t) }
	invoiced := func(t *testing.T, r *cancelRig) { r.issue(t, invoice.Issuer{MembershipID: r.by}) }
	pending := func(t *testing.T, r *cancelRig) receipt.ID { return r.record(t, 30_000) }
	released := func(t *testing.T, r *cancelRig) receipt.ID {
		id := r.record(t, 30_000)
		r.release(t, id, receipt.ReleaseOrderNotAwaitingToken)
		return id
	}
	applied := func(t *testing.T, r *cancelRig) receipt.ID {
		id := r.heldToken(t, 30_000)
		r.openReceivable(t, r.issue(t, invoice.Issuer{MembershipID: r.by}))
		require.Equal(t, receipt.EarmarkApplied, r.receipt(t, id).Earmark())
		return id
	}

	type want struct {
		ok     bool
		field  string // a *FieldError on errors.order with this reason
		reason string
		err    error // else this sentinel
	}
	ok := want{ok: true}
	required := want{field: "order", reason: "required"}
	notWanted := want{field: "order", reason: "not_allowed"}
	notAllowed := want{err: command.ErrOrderChoiceNotAllowed}
	for _, c := range []struct {
		name   string
		setup  setup
		choice receipt.OrderChoice
		want   want
	}{
		{"no order, no choice", plain, "", ok},
		{"no order, a choice", plain, receipt.OrderKeep, notWanted},
		{"released, a choice", released, receipt.OrderBackToQuotation, notWanted},
		{"released, no choice", released, "", ok},
		{"token_paid, missing", held(), "", required},
		{"token_paid, keep", held(), receipt.OrderKeep, notAllowed},
		{"token_paid, back to quotation", held(), receipt.OrderBackToQuotation, ok},
		{"token_paid, cancel the order (nothing else on it)", held(), receipt.OrderCancel, ok},
		{"confirmed, missing", held(confirmed), "", required},
		{"confirmed, keep", held(confirmed), receipt.OrderKeep, ok},
		{"confirmed, back to quotation", held(confirmed), receipt.OrderBackToQuotation, ok},
		{"packed, keep", held(confirmed, packed), receipt.OrderKeep, ok},
		{"packed, back to quotation", held(confirmed, packed), receipt.OrderBackToQuotation, ok},
		{"held while invoiced, a choice", held(invoiced), receipt.OrderKeep, notAllowed},
		{"held while invoiced, no choice", held(invoiced), "", ok},
		{"applied, a choice", applied, receipt.OrderBackToQuotation, notAllowed},
		{"applied, no choice", applied, "", ok},
		{"pending", pending, "", want{err: receipt.ErrEarmarkPending}},
		{"a choice outside the set", held(), "drop", want{field: "order", reason: "invalid"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			id := c.setup(t, r)
			r.tokenRig.money.locked = nil
			events := len(r.receipts.Events)
			err := r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, c.choice))
			if c.want.ok {
				require.NoError(t, err)
				require.True(t, r.receipt(t, id).IsCancelled())
				require.Equal(t, c.choice, r.cancelled(t, id).ForOrder.Choice)
				return
			}
			if c.want.field != "" {
				requireFieldError(t, err, c.want.field, c.want.reason)
			} else {
				require.ErrorIs(t, err, c.want.err)
			}
			require.False(t, r.receipt(t, id).IsCancelled(), "nothing written")
			require.Len(t, r.receipts.Events, events)
			if c.want.field != "money" {
				require.Empty(t, r.tokenRig.money.locked, "refused before any lock")
			}
		})
	}
}

// cancel_order takes the order cancel's money fields (ruling Q4), checked against the money on the order besides this
// receipt, under the customer's money lock (F2, F3): the order also holds a cleared cheque of 5,000. No money choice is
// required; a refund without its instruction is required; a refund dated before the cheque's money is before_money
// (F18); a refund after the business day is date_in_future; a refund without the right to record payments is refused
// (403); keep_as_advance goes through and the event carries it with the money the person was shown; and with any other
// choice the money fields are not allowed.
func TestCancelReceipt_CancelOrderCarriesTheMoneyChoice(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*cancelRig, receipt.ID) {
		r := newCancelRig(t)
		id := r.heldToken(t, 30_000)
		r.confirm(t)
		r.money.paid, r.money.paidAt = 5_000, time.Date(2026, 5, 30, 20, 0, 0, 0, time.UTC) // 2026-05-31 at +05:30
		r.money.taken = map[string]bool{"UTR-TAKEN": true}
		return r, id
	}
	refund := func(day0 string) *order.RefundInstruction {
		return &order.RefundInstruction{Method: string(payment.MethodNEFT), Reference: "UTR-R", RefundedOn: day(day0)}
	}
	for _, c := range []struct {
		name          string
		cmd           func(command.CancelReceiptCommand) command.CancelReceiptCommand
		field, reason string
		err           error
	}{
		{"no money choice", func(c command.CancelReceiptCommand) command.CancelReceiptCommand { return c }, "money", "required", nil},
		{"a refund without its instruction", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money = order.MoneyRefund
			return c
		}, "refund", "required", nil},
		{"a refund dated before the cheque's money", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyRefund, refund("2026-05-30")
			return c
		}, "refund.refunded_on", "before_money", nil},
		{"a refund after the business day", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyRefund, refund("2026-06-02")
			return c
		}, "refund.refunded_on", "date_in_future", nil},
		{"a refund by an unknown method", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyRefund, refund("2026-05-31")
			c.Refund.Method = "barter"
			return c
		}, "refund.method", "invalid", nil},
		{"a refund reference past 100 characters", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyRefund, refund("2026-05-31")
			c.Refund.Reference = strings.Repeat("r", 101)
			return c
		}, "refund.reference", "too_long", nil},
		{"a refund reference holding NUL", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyRefund, refund("2026-05-31")
			c.Refund.Reference = "UTR\x00R"
			return c
		}, "refund.reference", "invalid_characters", nil},
		{"a refund reference another payment has", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyRefund, refund("2026-05-31")
			c.Refund.Reference = "UTR-TAKEN"
			return c
		}, "", "", payment.ErrAlreadyExistsForExternalReference},
		{"a refund without the right to record payments", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund, c.CanRefund = order.MoneyRefund, refund("2026-05-31"), false
			return c
		}, "", "", command.ErrRefundNotPermitted},
		{"an instruction with keep as advance", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Money, c.Refund = order.MoneyKeepAsAdvance, refund("2026-05-31")
			return c
		}, "refund", "not_allowed", nil},
		{"money with the choice to keep the order", func(c command.CancelReceiptCommand) command.CancelReceiptCommand {
			c.Order, c.Money = receipt.OrderKeep, order.MoneyKeepAsAdvance
			return c
		}, "money", "not_allowed", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, id := setup(t)
			err := r.cancelHandler().Handle(t.Context(), c.cmd(r.cancelCmd(id, receipt.OrderCancel)))
			if c.err != nil {
				require.ErrorIs(t, err, c.err)
			} else {
				requireFieldError(t, err, c.field, c.reason)
			}
			require.False(t, r.receipt(t, id).IsCancelled(), "nothing written")
		})
	}

	r, id := setup(t)
	cmd := r.cancelCmd(id, receipt.OrderCancel)
	cmd.Money = order.MoneyKeepAsAdvance
	require.NoError(t, r.cancelHandler().Handle(t.Context(), cmd))
	got := r.cancelled(t, id).ForOrder
	require.Equal(t, receipt.ForOrder{Choice: receipt.OrderCancel, Money: order.MoneyKeepAsAdvance, MoneySeenPaise: 5_000,
		OrderStateSeen: order.StateConfirmed}, got)

	r, id = setup(t)
	cmd = r.cancelCmd(id, receipt.OrderCancel)
	cmd.Money, cmd.Refund = order.MoneyRefund, refund("2026-05-31")
	require.NoError(t, r.cancelHandler().Handle(t.Context(), cmd), "a refund dated the day the cheque's money came")
	require.Equal(t, refund("2026-05-31"), r.cancelled(t, id).ForOrder.Refund)
}

// F3b: a cheque allocated to the order still in hand or deposited is money coming; cancel_order refuses (409
// order_has_cheques_in_hand), listing it, and writes nothing: the person hands it back or re-allocates it first.
func TestCancelReceipt_CancelOrderRefusesChequesInHand(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	id := r.heldToken(t, 30_000)
	r.confirm(t)
	cheque := order.ChequeRef{ID: uuid.NewString(), Number: "000451", AmountPaise: 7_000, Status: "deposited"}
	r.money.inHand = []order.ChequeRef{cheque}
	cmd := r.cancelCmd(id, receipt.OrderCancel)
	cmd.Money = order.MoneyKeepAsAdvance

	err := r.cancelHandler().Handle(t.Context(), cmd)
	var inHand *order.ChequesInHandError
	require.ErrorAs(t, err, &inHand)
	require.ErrorIs(t, err, order.ErrChequesInHand)
	require.Equal(t, []order.ChequeRef{cheque}, inHand.Cheques)
	require.False(t, r.receipt(t, id).IsCancelled())
	require.Equal(t, receipt.EarmarkHeld, r.receipt(t, id).Earmark())
}

// F10: an applied token's cancel takes no choice; its application is reversed, and the order's step clears the ref to it
// (a fact) and records the step applied: the receipt's order effect is never left pending.
func TestCancelReceipt_AppliedTokenHasNoPendingEffect(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	id := r.heldToken(t, 30_000)
	r.openReceivable(t, r.issue(t, invoice.Issuer{MembershipID: r.by}))
	require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, "")))
	c := r.cancelled(t, id)
	require.Equal(t, r.orderID.String(), c.OrderID, "the event names the order")

	r.deliver(t, c)
	_, has := r.order(t).TokenRef()
	require.False(t, has, "the ref to the cancelled receipt is cleared")
	require.Equal(t, order.StateInvoiced, r.order(t).State())
	e := r.effect(t, id)
	require.Equal(t, receipteffect.Applied, e.Status())
	require.Equal(t, order.StateInvoiced, e.OrderState())
}

// F10 row "held + any state past packed": the order is invoiced while its token is still held (the second before the
// receivable's event applies it). A choice is not allowed; with none the receipt is cancelled and released
// (receipt_cancelled), and the receivable's event then applies nothing.
func TestCancelReceipt_HeldWhileInvoicedTakesNoChoice(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	id := r.heldToken(t, 30_000)
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})

	require.ErrorIs(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, receipt.OrderKeep)), command.ErrOrderChoiceNotAllowed)
	require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, "")))
	got := r.receipt(t, id)
	require.True(t, got.IsCancelled())
	require.Equal(t, receipt.EarmarkReleased, got.Earmark())
	require.Equal(t, receipt.ReleaseReceiptCancelled, got.EarmarkReason())

	r.openReceivable(t, inv)
	require.Empty(t, r.apps.Rows, "the receivable's event applies nothing")
	require.EqualValues(t, 100_000, r.outstanding(t, inv))
}

// Only the applications that stand are reversed: one already reversed is left as it is; the receipt's money is on
// account again and it is cancelled, the reversals carrying the cancel's reason and author.
func TestCancelReceipt_ReversesOnlyLiveApplications(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	rc := r.storedReceipt(t, r.lead, nil)
	a := r.doc(creditapplication.TargetOpening, r.lead, 50_000)
	b := r.doc(creditapplication.TargetOpening, r.lead, 50_000)
	_, err := r.applyCredit().Handle(t.Context(), r.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), openingLine(a, 2_000), openingLine(b, 3_000)))
	require.NoError(t, err)
	live, err := r.apps.ListLiveBySource(t.Context(), r.tid, rc.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 2)
	_, err = r.reverseApplication().Handle(t.Context(), command.ReverseCreditApplicationCommand{TenantID: r.tid, Author: r.author,
		ApplicationID: live[0].ID(), Reason: "wrong bill"})
	require.NoError(t, err)
	rows := len(r.apps.Rows)

	require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(rc.ID(), "")))
	require.True(t, rc.IsCancelled())
	require.EqualValues(t, 10_000, rc.OnAccountPaise())
	require.Len(t, r.apps.Rows, rows+1, "one reversal: the live application's")
	left, err := r.apps.ListLiveBySource(t.Context(), r.tid, rc.ID().String())
	require.NoError(t, err)
	require.Empty(t, left)
	for _, x := range r.apps.Rows {
		if x.ReversesID() == live[1].ID() {
			require.Equal(t, "entered by mistake", x.Reason())
			require.Equal(t, creditapplication.Author{MembershipID: r.by}, x.Author())
			require.Equal(t, businessDay, x.AppliedOn())
		}
	}
}

// A receipt applied in two batches is cancelled with one reversal batch: one write, both applications undone.
func TestCancelReceipt_ReversesInOneBatch(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	rc := r.storedReceipt(t, r.lead, nil)
	a := r.doc(creditapplication.TargetOpening, r.lead, 50_000)
	b := r.doc(creditapplication.TargetOpening, r.lead, 50_000)
	for _, line := range []creditapplication.Line{openingLine(a, 2_000), openingLine(b, 3_000)} {
		_, err := r.applyCredit().Handle(t.Context(), r.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), line))
		require.NoError(t, err)
	}
	batches := r.apps.Batches

	require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(rc.ID(), "")))
	require.Equal(t, batches+1, r.apps.Batches, "one reversal batch")
	left, err := r.apps.ListLiveBySource(t.Context(), r.tid, rc.ID().String())
	require.NoError(t, err)
	require.Empty(t, left)
}

// An order_transfer receipt (the advance a cancelled order's money became) is cancelled only to undo a cheque of that
// order the bank returned after the settlement: asked under P from the moment the settlement wrote it, none returned is
// 409 order_transfer_not_returned and writes nothing; a return since lets the person cancel it.
func TestCancelReceipt_ATransferIsCancelledOnlyAfterAReturn(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	from := uuid.NewString()
	written := now().Add(-time.Hour)
	transfer, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(uuid.NewString()), TenantID: r.tid, NumberSeq: 7,
		CustomerLeadID: r.lead, FromOrderID: from, OrderNumber: "SO-0042", AmountPaise: 5_000, ReceivedOn: written, By: r.by, Now: written})
	require.NoError(t, err)
	require.NoError(t, r.receipts.Add(t.Context(), transfer))

	err = r.cancelHandler().Handle(t.Context(), r.cancelCmd(transfer.ID(), ""))
	require.ErrorIs(t, err, receipt.ErrTransferNotReturned)
	require.False(t, r.receipt(t, transfer.ID()).IsCancelled())
	require.Equal(t, []string{from + "@" + written.UTC().Format(time.RFC3339)}, r.money.returnsAsked, "since the settlement wrote it")

	r.money.returned = map[string]int64{from: 2_000}
	require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(transfer.ID(), "")))
	require.True(t, r.receipt(t, transfer.ID()).IsCancelled())
}

// An applied token cancelled: its application is reversed and the invoice owes it again; the money side moves no order.
func TestCancelReceipt_InvoicedTokenOwesAgain(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	id := r.heldToken(t, 30_000)
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	r.openReceivable(t, inv)
	require.EqualValues(t, 70_000, r.outstanding(t, inv))
	drained := len(r.orders.DrainedEvents)

	require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, "")))
	require.EqualValues(t, 100_000, r.outstanding(t, inv), "the invoice owes the token again")
	require.Len(t, r.orders.DrainedEvents, drained, "no order event")
	require.Equal(t, []string{r.lead}, r.tokenRig.money.locked[len(r.tokenRig.money.locked)-1:])
}

// The order's step on each choice (O; cancel_order O then P), each recorded applied in its transaction:
// token_paid back to quotation; confirmed kept without its token; packed back to quotation asks for its stock release;
// cancel_order cancels it with the person's money choice and refund instruction. An operator's cancel moves the order
// with the session's membership (by_membership_id) and names the operator person on the order's cancel. A redelivery
// changes nothing.
func TestApplyReceiptCancel_EachChoice(t *testing.T) {
	t.Parallel()
	refund := &order.RefundInstruction{Method: string(payment.MethodNEFT), Reference: "UTR-R", RefundedOn: day("2026-05-31")}
	for _, c := range []struct {
		name     string
		states   []func(*cancelRig, *testing.T)
		choice   receipt.OrderChoice
		operator bool
		check    func(t *testing.T, r *cancelRig, o *order.Order)
	}{
		{"token_paid back to quotation", nil, receipt.OrderBackToQuotation, false, func(t *testing.T, _ *cancelRig, o *order.Order) {
			require.Equal(t, order.StateQuotationApproved, o.State())
		}},
		{"confirmed kept", []func(*cancelRig, *testing.T){(*cancelRig).confirm}, receipt.OrderKeep, false, func(t *testing.T, _ *cancelRig, o *order.Order) {
			require.Equal(t, order.StateConfirmed, o.State())
			_, has := o.TokenRef()
			require.False(t, has, "the ref is cleared")
		}},
		{"packed back to quotation", []func(*cancelRig, *testing.T){(*cancelRig).confirm, (*cancelRig).pack}, receipt.OrderBackToQuotation, false,
			func(t *testing.T, _ *cancelRig, o *order.Order) {
				require.Equal(t, order.StateQuotationApproved, o.State())
				release, since := o.StockReleasePending()
				require.NotEmpty(t, release, "its stock release is asked for")
				require.NotNil(t, since)
			}},
		{"cancel the order", []func(*cancelRig, *testing.T){(*cancelRig).confirm}, receipt.OrderCancel, false, func(t *testing.T, r *cancelRig, o *order.Order) {
			require.Equal(t, order.StateCancelled, o.State())
			require.Equal(t, order.MoneyRefund, o.CancelMoney())
			require.Equal(t, "token receipt cancelled: entered by mistake", o.CancellationReason())
			ce := lastCancelled(t, r)
			require.Equal(t, refund, ce.Refund)
			require.Equal(t, r.by, ce.CancelledByMembership)
			require.Empty(t, ce.CancelledByOperatorPersonID)
		}},
		{"an operator cancels the order", []func(*cancelRig, *testing.T){(*cancelRig).confirm}, receipt.OrderCancel, true,
			func(t *testing.T, r *cancelRig, o *order.Order) {
				require.Equal(t, order.StateCancelled, o.State())
				ce := lastCancelled(t, r)
				require.Equal(t, r.by, ce.CancelledByMembership, "the session's membership moves the order")
				require.Equal(t, r.operator, ce.CancelledByOperatorPersonID, "the operator person is named")
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			id := r.heldToken(t, 30_000)
			for _, s := range c.states {
				s(r, t)
			}
			r.money.paid = 5_000
			cmd := r.cancelCmd(id, c.choice)
			if c.choice == receipt.OrderCancel {
				cmd.Money, cmd.Refund = order.MoneyRefund, refund
			}
			if c.operator {
				cmd.Author = creditapplication.Author{OperatorPersonID: r.operator}
			}
			require.NoError(t, r.cancelHandler().Handle(t.Context(), cmd))
			ev := r.cancelled(t, id)
			require.Equal(t, r.by, ev.Actor)

			r.deliver(t, ev)
			o := r.order(t)
			c.check(t, r, o)
			e := r.effect(t, id)
			require.Equal(t, receipteffect.Applied, e.Status())
			require.Empty(t, e.Reason())
			require.Equal(t, o.State(), e.OrderState())
			require.Equal(t, r.by, e.By())

			state, drained := o.State(), len(r.orders.DrainedEvents)
			r.deliver(t, ev)
			require.Equal(t, state, r.order(t).State(), "a redelivery changes nothing")
			require.Len(t, r.orders.DrainedEvents, drained)
			require.Equal(t, 1, r.effects.Len())
		})
	}
}

// lastCancelled is the order's last cancelled event.
func lastCancelled(t *testing.T, r *cancelRig) order.CancelledEvent {
	t.Helper()
	for i := len(r.orders.DrainedEvents) - 1; i >= 0; i-- {
		if ce, ok := r.orders.DrainedEvents[i].(order.CancelledEvent); ok {
			return ce
		}
	}
	t.Fatal("the order was not cancelled")
	return order.CancelledEvent{}
}

// Q7: cancel_order is accepted on a confirmed order, but the order is invoiced before its step runs. The step fails,
// recorded (never silent, never another choice made for the person): the receipt stays cancelled, the order stays
// invoiced and is not cancelled, its ref to the cancelled receipt is cleared (a fact), and the outcome is failed /
// order_moved_on with the order's state then. No settlement starts. A redelivery records nothing more.
func TestCancelReceipt_OrderMovedOnRecordsFailedEffect(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	id := r.heldToken(t, 30_000)
	r.confirm(t)
	cmd := r.cancelCmd(id, receipt.OrderCancel)
	cmd.Money = order.MoneyKeepAsAdvance
	r.money.paid = 5_000
	require.NoError(t, r.cancelHandler().Handle(t.Context(), cmd))
	r.issue(t, invoice.Issuer{MembershipID: r.by}) // packed and invoiced before the order's step runs

	ev := r.cancelled(t, id)
	r.deliver(t, ev)
	require.True(t, r.receipt(t, id).IsCancelled())
	o := r.order(t)
	require.Equal(t, order.StateInvoiced, o.State())
	_, has := o.TokenRef()
	require.False(t, has, "the ref to the cancelled receipt is cleared")
	e := r.effect(t, id)
	require.Equal(t, receipteffect.Failed, e.Status())
	require.Equal(t, receipteffect.ReasonOrderMovedOn, e.Reason())
	require.Equal(t, order.StateInvoiced, e.OrderState())
	for _, d := range r.orders.DrainedEvents {
		_, isCancel := d.(order.CancelledEvent)
		require.False(t, isCancel, "no settlement: the order was not cancelled")
	}

	r.deliver(t, ev)
	require.Equal(t, 1, r.effects.Len())
	require.Equal(t, receipteffect.Failed, r.effect(t, id).Status())
}

// F3a: the person was shown 5,000 of other money on the order; a cheque payment of 2,000 clears (or a cheque comes into
// hand) before the order's step. The step re-reads the money under the order's lock and the customer's, finds it
// changed, records failed / money_changed with the order's state, and does not cancel the order. It applies only what
// every choice offered shares, so the order never keeps a token that is gone: a token_paid order (offered back to
// quotation or cancel) goes back to quotation_approved, as a returned token does (no stock to release); a confirmed or
// packed order (offered keep too) stays, and drops its ref to the cancelled receipt. Nothing is chosen for the person.
func TestCancelReceipt_CancelOrderMoneyChangedRecordsFailed(t *testing.T) {
	t.Parallel()
	changes := map[string]func(r *cancelRig){
		"a cheque payment cleared": func(r *cancelRig) { r.money.paid += 2_000 },
		"a cheque now in hand": func(r *cancelRig) {
			r.money.inHand = []order.ChequeRef{{ID: uuid.NewString(), Number: "000777", AmountPaise: 2_000, Status: "in_hand"}}
		},
	}
	for _, c := range []struct {
		state  string
		states []func(*cancelRig, *testing.T)
		after  order.State
	}{
		{"token_paid", nil, order.StateQuotationApproved},
		{"confirmed", []func(*cancelRig, *testing.T){(*cancelRig).confirm}, order.StateConfirmed},
		{"packed", []func(*cancelRig, *testing.T){(*cancelRig).confirm, (*cancelRig).pack}, order.StatePacked},
	} {
		for name, change := range changes {
			t.Run(c.state+", "+name, func(t *testing.T) {
				t.Parallel()
				r := newCancelRig(t)
				id := r.heldToken(t, 30_000)
				for _, s := range c.states {
					s(r, t)
				}
				r.money.paid = 5_000
				cmd := r.cancelCmd(id, receipt.OrderCancel)
				cmd.Money = order.MoneyKeepAsAdvance
				require.NoError(t, r.cancelHandler().Handle(t.Context(), cmd))
				ev := r.cancelled(t, id)
				require.EqualValues(t, 5_000, ev.ForOrder.MoneySeenPaise)

				change(r)
				reads := r.money.reads
				r.tokenRig.money.locked = nil
				r.deliver(t, ev)
				require.Greater(t, r.money.reads, reads, "the money is read again")
				require.Equal(t, []string{r.lead}, r.tokenRig.money.locked, "under the customer's money lock")
				o := r.order(t)
				require.Equal(t, c.after, o.State(), "the order is not cancelled")
				_, has := o.TokenRef()
				require.False(t, has, "the order no longer names the cancelled receipt")
				release, _ := o.StockReleasePending()
				require.Empty(t, release, "no stock release: the person did not send it back")
				e := r.effect(t, id)
				require.Equal(t, receipteffect.Failed, e.Status())
				require.Equal(t, receipteffect.ReasonMoneyChanged, e.Reason())
				require.Equal(t, c.after, e.OrderState())
			})
		}
	}
}

// keep on an order that went on while the choice travelled (invoiced, dispatching, dispatched, delivered) is what the
// person chose: the order goes on without its token and the step is applied. A cancelled order is not kept: failed /
// order_moved_on, and the ref to the cancelled receipt is cleared.
func TestApplyReceiptCancel_KeepOnAnOrderThatWentOn(t *testing.T) {
	t.Parallel()
	invoiced := func(r *cancelRig, t *testing.T) { r.issue(t, invoice.Issuer{MembershipID: r.by}) }
	move := func(f func(o *order.Order, r *cancelRig) error) func(*cancelRig, *testing.T) {
		return func(r *cancelRig, t *testing.T) { r.step(t, func(o *order.Order) error { return f(o, r) }) }
	}
	dispatching := move(func(o *order.Order, r *cancelRig) error { return o.StartDispatch(r.by, now()) })
	dispatched := move(func(o *order.Order, r *cancelRig) error { return o.ConfirmDispatch(uuid.NewString(), r.by, now()) })
	delivered := move(func(o *order.Order, r *cancelRig) error { return o.MarkDelivered(r.by, now()) })
	cancelled := move(func(o *order.Order, r *cancelRig) error {
		return o.Cancel("customer withdrew", "", nil, r.by, "", now())
	})
	for _, c := range []struct {
		name    string
		since   []func(*cancelRig, *testing.T)
		want    order.State
		applied bool
	}{
		{"invoiced", []func(*cancelRig, *testing.T){invoiced}, order.StateInvoiced, true},
		{"dispatching", []func(*cancelRig, *testing.T){invoiced, dispatching}, order.StateDispatching, true},
		{"dispatched", []func(*cancelRig, *testing.T){invoiced, dispatching, dispatched}, order.StateDispatched, true},
		{"delivered", []func(*cancelRig, *testing.T){invoiced, dispatching, dispatched, delivered}, order.StateDelivered, true},
		{"cancelled", []func(*cancelRig, *testing.T){cancelled}, order.StateCancelled, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			id := r.heldToken(t, 30_000)
			r.confirm(t)
			require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, receipt.OrderKeep)))
			for _, s := range c.since {
				s(r, t)
			}

			r.deliver(t, r.cancelled(t, id))
			o := r.order(t)
			require.Equal(t, c.want, o.State())
			_, has := o.TokenRef()
			require.False(t, has, "the ref to the cancelled receipt is cleared")
			e := r.effect(t, id)
			require.Equal(t, c.want, e.OrderState())
			if c.applied {
				require.Equal(t, receipteffect.Applied, e.Status())
				require.Empty(t, e.Reason())
				return
			}
			require.Equal(t, receipteffect.Failed, e.Status())
			require.Equal(t, receipteffect.ReasonOrderMovedOn, e.Reason())
		})
	}
}

// The event carries the order's state the person chose on (order_state_seen). An order that has since moved in a way
// that changes what the choice means fails the step (order_moved_on, with its state), and only the ref to the cancelled
// receipt goes: back to quotation chosen on a confirmed order that was packed since would un-pack it; cancel_order
// chosen on a confirmed order would cancel a packed one; back to quotation chosen on a token_paid order would release
// the stock of one confirmed since. keep means the same on a packed order (it goes on without its token). An event
// without the field (it is optional) is decided by the order's state alone.
func TestApplyReceiptCancel_AChoiceMadeOnAnotherStateIsMovedOn(t *testing.T) {
	t.Parallel()
	confirm, pack := (*cancelRig).confirm, (*cancelRig).pack
	for _, c := range []struct {
		name      string
		before    []func(*cancelRig, *testing.T)
		choice    receipt.OrderChoice
		since     []func(*cancelRig, *testing.T)
		unseen    bool // the event carries no order_state_seen
		want      order.State
		movedOn   bool
		seenState order.State
	}{
		{"back to quotation on confirmed, packed since", []func(*cancelRig, *testing.T){confirm}, receipt.OrderBackToQuotation,
			[]func(*cancelRig, *testing.T){pack}, false, order.StatePacked, true, order.StateConfirmed},
		{"cancel_order on confirmed, packed since", []func(*cancelRig, *testing.T){confirm}, receipt.OrderCancel,
			[]func(*cancelRig, *testing.T){pack}, false, order.StatePacked, true, order.StateConfirmed},
		{"back to quotation on token_paid, confirmed since", nil, receipt.OrderBackToQuotation,
			[]func(*cancelRig, *testing.T){confirm}, false, order.StateConfirmed, true, order.StateTokenPaid},
		{"keep on confirmed, packed since", []func(*cancelRig, *testing.T){confirm}, receipt.OrderKeep,
			[]func(*cancelRig, *testing.T){pack}, false, order.StatePacked, false, order.StateConfirmed},
		{"back to quotation on confirmed, nothing since", []func(*cancelRig, *testing.T){confirm}, receipt.OrderBackToQuotation,
			nil, false, order.StateQuotationApproved, false, order.StateConfirmed},
		{"an event without the state seen", []func(*cancelRig, *testing.T){confirm}, receipt.OrderBackToQuotation,
			[]func(*cancelRig, *testing.T){pack}, true, order.StateQuotationApproved, false, order.StateConfirmed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			id := r.heldToken(t, 30_000)
			for _, s := range c.before {
				s(r, t)
			}
			require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, c.choice)))
			ev := r.cancelled(t, id)
			require.Equal(t, c.seenState, ev.ForOrder.OrderStateSeen, "the event names the state the person chose on")
			if c.unseen {
				ev.ForOrder.OrderStateSeen = ""
			}
			for _, s := range c.since {
				s(r, t)
			}

			r.deliver(t, ev)
			o := r.order(t)
			require.Equal(t, c.want, o.State())
			_, has := o.TokenRef()
			require.False(t, has, "the order no longer names the cancelled receipt")
			e := r.effect(t, id)
			require.Equal(t, c.want, e.OrderState())
			if !c.movedOn {
				require.Equal(t, receipteffect.Applied, e.Status())
				return
			}
			require.Equal(t, receipteffect.Failed, e.Status())
			require.Equal(t, receipteffect.ReasonOrderMovedOn, e.Reason())
			release, _ := o.StockReleasePending()
			require.Empty(t, release, "nothing chosen for the person")
		})
	}
}

// The earmark moves while the cancel waits for the customer's money lock: the order is cancelled and releases it, or
// its invoice applies it. The choice the first read offered is refused as the order's state (409
// order_choice_not_allowed), as the first check would refuse it, never as the field (422): the input was right a moment
// ago. Nothing is written. Only the receipt moves here: the order the money side read unlocked is its snapshot.
func TestCancelReceipt_EarmarkMovedWhileWaitingRefusesAsTheOrder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		move func(t *testing.T, r *cancelRig, id receipt.ID)
	}{
		{"released: the order was cancelled", func(t *testing.T, r *cancelRig, id receipt.ID) {
			require.NoError(t, r.receipts.UpdateByID(t.Context(), r.tid, id, func(rc *receipt.Receipt) (bool, error) {
				return rc.ReleaseEarmark(receipt.ReleaseOrderCancelled, now())
			}))
		}},
		{"applied: the order's invoice took it", func(t *testing.T, r *cancelRig, id receipt.ID) {
			require.NoError(t, r.receipts.UpdateByID(t.Context(), r.tid, id, func(rc *receipt.Receipt) (bool, error) {
				_, moved := rc.ApplyEarmark(100_000, now())
				return moved, nil
			}))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			id := r.heldToken(t, 30_000)
			r.confirm(t)
			lock := &hookedLock{fakeMoneyLock: &fakeMoneyLock{}, then: func() { c.move(t, r, id) }}

			err := r.cancelHandlerWith(lock).Handle(t.Context(), r.cancelCmd(id, receipt.OrderKeep))
			require.ErrorIs(t, err, command.ErrOrderChoiceNotAllowed)
			var fe *command.FieldError
			require.NotErrorAs(t, err, &fe, "a state conflict, not a field")
			require.Equal(t, []string{r.lead}, lock.locked, "refused under the lock")
			require.False(t, r.receipt(t, id).IsCancelled(), "nothing written")
		})
	}
}

// A receipt with no order raises no order step; the order's step ignores a cancel of a receipt its order does not name
// (no ledger row), and a malformed command (no actor) is refused.
func TestApplyReceiptCancel_OnlyTheOrdersOwnToken(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	other := receipt.ID(uuid.NewString())
	require.NoError(t, r.applyHandler().Handle(t.Context(), command.ApplyReceiptCancelCommand{TenantID: r.tid, OrderID: r.orderID, ReceiptID: other,
		Reason: "x", By: r.by}))
	require.Zero(t, r.effects.Len())
	err := r.applyHandler().Handle(t.Context(), command.ApplyReceiptCancelCommand{TenantID: r.tid, OrderID: r.orderID, ReceiptID: other, Reason: "x",
		By: memberid.ID("")})
	require.ErrorIs(t, err, order.ErrInvalid)
}

// The order moves while the cancel waits for the customer's money lock: its invoice is issued, so keep is no longer
// offered. The money side reads the order again under the lock and refuses (409 order_choice_not_allowed, not a field),
// writing nothing, instead of committing a choice its step would record as failed / order_moved_on.
func TestCancelReceipt_OrderMovedWhileWaitingRefusesTheChoice(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	id := r.heldToken(t, 30_000)
	r.confirm(t)
	lock := &hookedLock{fakeMoneyLock: &fakeMoneyLock{}, then: func() { r.issue(t, invoice.Issuer{MembershipID: r.by}) }}

	err := r.cancelHandlerWith(lock).Handle(t.Context(), r.cancelCmd(id, receipt.OrderKeep))
	require.ErrorIs(t, err, command.ErrOrderChoiceNotAllowed)
	var fe *command.FieldError
	require.NotErrorAs(t, err, &fe, "a state conflict, not a field")
	require.Equal(t, order.StateInvoiced, r.order(t).State())
	require.False(t, r.receipt(t, id).IsCancelled(), "nothing written")
}

// AC3b part 3: "Try again" of a receipt cancel the order has not answered sends the cancel's own word to the order again
// (the same event, from what the cancel kept), under the customer's money lock. Once the order's step is recorded, or when the
// order no longer names the receipt, nothing waits; a receipt that was not cancelled, or has no order, has no such step.
func TestResendReceiptCancel(t *testing.T) {
	t.Parallel()
	r := newCancelRig(t)
	resend := command.NewResendReceiptCancelHandler(fakeUoW{}, r.tokenRig.money, r.receipts, r.orders, r.effects, now)
	id := r.heldToken(t, 30_000)
	cmd := command.ResendReceiptCancelCommand{TenantID: r.tid, ReceiptID: id}
	require.ErrorIs(t, resend.Handle(t.Context(), cmd), command.ErrNothingPending, "not cancelled")

	err := r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, receipt.OrderBackToQuotation))
	require.NoError(t, err)
	first := r.cancelled(t, id)
	r.receipts.Events = nil

	require.NoError(t, resend.Handle(t.Context(), cmd))
	require.Len(t, r.receipts.Events, 1)
	require.Equal(t, first, r.receipts.Events[0], "the same word to the order")

	// an order that no longer names the receipt as its token has nothing waiting: no word again, no clock restarted
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, order.ID(r.orderID), func(o *order.Order) (bool, error) {
		reopened, err := o.ReopenToken(order.TokenRef{Kind: order.TokenReceipt, ID: id.String()}, r.by, now())
		require.NoError(t, err)
		require.True(t, reopened)
		return true, nil
	}))
	r.receipts.Events = nil
	require.ErrorIs(t, resend.Handle(t.Context(), cmd), command.ErrNothingPending, "the order no longer names it")
	require.Empty(t, r.receipts.Events)

	r.deliver(t, first)
	require.ErrorIs(t, resend.Handle(t.Context(), cmd), command.ErrNothingPending, "the order answered")

	plain := r.storedReceipt(t, r.lead, nil).ID()
	err = r.cancelHandler().Handle(t.Context(), r.cancelCmd(plain, receipt.OrderNoChoice))
	require.NoError(t, err)
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendReceiptCancelCommand{TenantID: r.tid, ReceiptID: plain}), command.ErrNothingPending, "no order")
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendReceiptCancelCommand{TenantID: r.tid, ReceiptID: receipt.ID(uuid.NewString())}), receipt.ErrNotFound)
}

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

func (f fixedFacts) GetOrderMoneyFacts(context.Context, tenancy.ID, string, string) (order.MoneyFacts, error) {
	return f.facts, nil
}

func (fixedFacts) ListChequesInHandForOrder(context.Context, tenancy.ID, string) ([]order.ChequeRef, error) {
	return nil, nil
}

func (fixedFacts) PaymentReferenceTaken(context.Context, tenancy.ID, string) (bool, error) {
	return false, nil
}

func (fixedFacts) ChequeReturnedSincePaise(context.Context, tenancy.ID, string, time.Time) (int64, error) {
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
