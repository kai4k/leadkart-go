package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

func (w *world) cancelHandler() command.CancelPaymentHandler {
	return command.NewCancelPaymentHandler(w.uow, w.money, w.apps, w.payments, w.bills, w.openings, clock, newAppID)
}

// cancelCmd cancels payment p with reason, by w's member, on the business day.
func (w *world) cancelCmd(p payment.ID, reason string) command.CancelPaymentCommand {
	return command.CancelPaymentCommand{TenantID: w.tenantID, Author: creditapplication.Author{MembershipID: w.actor}, PaymentID: p,
		Reason: reason, Today: creditToday}
}

// Review Focus 3: a payment some of whose applications were already undone. Only the live one is reversed (one new
// reversal, with the cancellation's reason), and the payment is cancelled whole: all its money back on account.
func TestCancelPayment_ReversesOnlyLiveApplications(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	p := w.advance(sup, 10000)
	b1, b2 := w.openBillOf(sup, 5000, bill.ReviewOK, ""), w.openBillOf(sup, 5000, bill.ReviewOK, "")
	apps := w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(b1.String(), 3000), toBill(b2.String(), 2000))
	_, err := w.reverseHandler().Handle(t.Context(), w.reverseCmd(apps[0], "wrong bill"))
	require.NoError(t, err)
	rows := len(w.apps.Rows)

	require.NoError(t, w.cancelHandler().Handle(t.Context(), w.cancelCmd(p, " keyed twice ")))

	require.Len(t, w.apps.Rows, rows+1, "one reversal: b1's application was undone already")
	rev := w.reversalOf(apps[1])
	require.NotNil(t, rev)
	require.Equal(t, "keyed twice", rev.Reason())
	require.Equal(t, creditapplication.Author{MembershipID: w.actor}, rev.Author())
	require.Equal(t, creditToday, rev.AppliedOn())
	got := w.payments.Payments[p]
	require.NotNil(t, got.CancelledAt())
	require.Equal(t, "keyed twice", got.CancelReason())
	require.Equal(t, creditapplication.Author{MembershipID: w.actor}, got.CancelledBy())
	require.EqualValues(t, 10000, got.OnAccountPaise(), "on account is the amount: nothing of it is applied")
	require.EqualValues(t, 5000, w.bills.Bills[b1].Outstanding())
	require.EqualValues(t, 5000, w.bills.Bills[b2].Outstanding())
	require.Len(t, reversedEvents(w.apps.Events), 2, "the undo, then the cancellation's one reversal")
}

// LeadKart staff cancel inside the company's operator scope (ADR 0080): the payment and its reversals name the
// operator person. Every live application is reversed, a bill and an opening bill alike.
func TestCancelPayment_ByTheOperatorPerson(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	p := w.advance(sup, 10000)
	b := w.openBillOf(sup, 5000, bill.ReviewOK, "")
	o := w.openingOf(sup, openingpayable.KindBill, 7000, "")
	apps := w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 4000), toOpening(o.String(), 6000))
	operator := creditapplication.Author{OperatorPersonID: newID()}
	cmd := w.cancelCmd(p, "wrong supplier")
	cmd.Author = operator

	require.NoError(t, w.cancelHandler().Handle(t.Context(), cmd))

	require.Equal(t, operator, w.payments.Payments[p].CancelledBy())
	for _, a := range apps {
		require.Equal(t, operator, w.reversalOf(a).Author())
	}
	require.EqualValues(t, 5000, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 7000, w.openings.Store[o].OutstandingPaise())
	require.EqualValues(t, 10000, w.payments.Payments[p].OnAccountPaise())
}

func TestCancelPayment_Twice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	p := w.advance(sup, 10000)
	w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(w.openBillOf(sup, 5000, bill.ReviewOK, "").String(), 3000))
	require.NoError(t, w.cancelHandler().Handle(t.Context(), w.cancelCmd(p, "keyed twice")))
	rows, batches, version := len(w.apps.Rows), w.apps.Batches, w.payments.Payments[p].Version()

	err := w.cancelHandler().Handle(t.Context(), w.cancelCmd(p, "again"))
	require.ErrorIs(t, err, payment.ErrAlreadyCancelled)
	require.Len(t, w.apps.Rows, rows, "nothing written")
	require.Equal(t, batches, w.apps.Batches)
	require.Equal(t, version, w.payments.Payments[p].Version())
	require.Equal(t, "keyed twice", w.payments.Payments[p].CancelReason())
}

// Each refusal names its sentinel, the payment's own (never the applications'), and adds no entry.
func TestCancelPayment_Refusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cmd  func(w *world, p payment.ID) command.CancelPaymentCommand
		want error
	}{
		{name: "a blank reason", want: payment.ErrInvalid,
			cmd: func(w *world, p payment.ID) command.CancelPaymentCommand { return w.cancelCmd(p, " ") }},
		{name: "no author", want: payment.ErrInvalid,
			cmd: func(w *world, p payment.ID) command.CancelPaymentCommand {
				cmd := w.cancelCmd(p, "keyed twice")
				cmd.Author = creditapplication.Author{}
				return cmd
			}},
		{name: "no business day", want: payment.ErrInvalid,
			cmd: func(w *world, p payment.ID) command.CancelPaymentCommand {
				cmd := w.cancelCmd(p, "keyed twice")
				cmd.Today = time.Time{}
				return cmd
			}},
		{name: "a payment that is not there", want: payment.ErrNotFound,
			cmd: func(w *world, _ payment.ID) command.CancelPaymentCommand {
				return w.cancelCmd(payment.ID(newID()), "keyed twice")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := newID()
			p := w.advance(sup, 10000)
			w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(w.openBillOf(sup, 5000, bill.ReviewOK, "").String(), 3000))
			rows := len(w.apps.Rows)

			err := w.cancelHandler().Handle(t.Context(), tc.cmd(w, p))
			require.ErrorIs(t, err, tc.want)
			require.NotErrorIs(t, err, creditapplication.ErrInvalid, "the cancellation refuses with one sentinel")
			require.Len(t, w.apps.Rows, rows, "a refusal adds no entry")
			require.Nil(t, w.payments.Payments[p].CancelledAt())
		})
	}
}

// A cancellation takes its supplier's money lock first, then the payment, then the targets of its live applications.
func TestCancelPayment_LocksTheSupplierFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	o1 := w.openingOf(sup, openingpayable.KindBill, 9000, "")
	b2 := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	b9 := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	p := w.advance(sup, 10000)
	w.applied(sup, creditapplication.SourcePayment, p.String(), toOpening(o1.String(), 1000), toBill(b9.String(), 1000), toBill(b2.String(), 1000))
	log := &lockLog{}
	h := command.NewCancelPaymentHandler(w.uow, recordingMoneyLock{log}, w.apps, recordingPayments{w.payments, log}, recordingBills{w.bills, log},
		recordingOpenings{w.openings, log}, clock, newAppID)

	require.NoError(t, h.Handle(t.Context(), w.cancelCmd(p, "keyed twice")))
	require.Equal(t, "money "+sup, log.locks[0])
	require.Equal(t, "payment "+p.String(), log.locks[1])
	require.ElementsMatch(t, []string{"bill " + b2.String(), "bill " + b9.String(), "opening " + o1.String()}, log.locks[2:])
}
