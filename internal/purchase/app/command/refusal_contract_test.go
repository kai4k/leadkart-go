package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// The refusal contract of the credit writes, one with the customer's (orders): the same broken request answers the
// same refusal in both modules, so the shared web sheet shows one answer. The first met answers:
//
//  1. immutable facts, before any lock: the source not found, then another supplier's; then each target in request
//     order, not found, then another supplier's;
//  2. the source's state: its date, source_not_credit, exceeds_credit on the lines' sum;
//  3. each line in request order: not open, dated before, exceeds_outstanding.
//
// The cases are the request shapes on which the two modules answered differently (the apply-credit 2 task 6
// re-review's parity table, rows 1b, 2, 4, 5, 6), and its rows 7 and 8 that already agreed.
func TestApplyCredit_RefusalContract(t *testing.T) {
	t.Parallel()
	cancelled := func(w *world, sup string) string {
		p := w.advance(sup, 10000)
		require.NoError(w.t, w.payments.Payments[p].Cancel("keyed twice", creditapplication.Author{MembershipID: w.actor}, fixedNow))
		return p.String()
	}
	theirs := func(w *world) string { return w.openBillOf(newID(), 9000, bill.ReviewOK, "").String() }
	mine := func(w *world, sup string) string { return w.openBillOf(sup, 9000, bill.ReviewOK, "").String() }
	held := func(w *world, sup string) string { return w.openBillOf(sup, 9000, bill.ReviewNeedsReview, "").String() }
	for _, tc := range []struct {
		name string
		cmd  func(w *world, sup string) command.ApplyCreditCommand
		want error
		// line is the refused line's index, -1 when the source answers
		line  int
		field string
		// locked is whether the refusal is met under the supplier's money lock (an immutable fact never is)
		locked bool
	}{
		{name: "1b cancelled source + a missing target", want: bill.ErrNotFound, line: 0, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, cancelled(w, sup), toBill(newID(), 1000))
			}},
		{name: "2 another supplier's target + a source holding no credit", want: creditapplication.ErrNotSameParty, line: 0, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, cancelled(w, sup), toBill(theirs(w), 1000))
			}},
		{name: "4 more than the credit + another supplier's target", want: creditapplication.ErrNotSameParty, line: 1, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 1000).String(), toBill(mine(w, sup), 900), toBill(theirs(w), 900))
			}},
		{name: "4 more than the credit + a missing target", want: openingpayable.ErrNotFound, line: 1, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 1000).String(), toBill(mine(w, sup), 900), toOpening(newID(), 900))
			}},
		{name: "5 applied before the source's date + another supplier's target", want: creditapplication.ErrNotSameParty, line: 0, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				cmd := w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(theirs(w), 1000))
				cmd.AppliedOn = paidOn.AddDate(0, 0, -1)
				return cmd
			}},
		{name: "6 line 0 not open + line 1 another supplier's", want: creditapplication.ErrNotSameParty, line: 1, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(held(w, sup), 1000), toBill(theirs(w), 1000))
			}},
		{name: "6 line 0 not open + line 1 missing", want: bill.ErrNotFound, line: 1, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(held(w, sup), 1000), toBill(newID(), 1000))
			}},
		{name: "7 another supplier's source + a missing target", want: creditapplication.ErrNotSameParty, line: -1,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(newID(), 10000).String(), toBill(newID(), 1000))
			}},
		{name: "8 a missing source + another supplier's target", want: payment.ErrNotFound, line: -1,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, newID(), toBill(theirs(w), 1000))
			}},
		{name: "9 applied before the source's date + a source holding no credit", want: creditapplication.ErrAppliedBeforeDocument, line: -1, locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				cmd := w.applyCmd(sup, creditapplication.SourcePayment, cancelled(w, sup), toBill(held(w, sup), 1000))
				cmd.AppliedOn = paidOn.AddDate(0, 0, -1)
				return cmd
			}},
		{name: "1 a cancelled source + a line not open", want: creditapplication.ErrSourceNotCredit, line: -1, locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, cancelled(w, sup), toBill(held(w, sup), 1000))
			}},
		{name: "3 more than the credit + a line not open", want: creditapplication.ErrExceedsCredit, line: -1, locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 1000).String(), toBill(held(w, sup), 1001))
			}},
		{name: "10 nothing left on account + a line not open", want: creditapplication.ErrExceedsCredit, line: -1, locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				p := w.advance(sup, 1000)
				require.NoError(w.t, w.payments.Payments[p].UseCredit(1000, fixedNow))
				return w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toBill(held(w, sup), 1))
			}},
		{name: "1 an opening holding no credit + a line not open", want: creditapplication.ErrSourceNotCredit, line: -1, locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				owing := w.openingOf(sup, openingpayable.KindBill, 2000, "")
				return w.applyCmd(sup, creditapplication.SourceOpening, owing.String(), toBill(held(w, sup), 1000))
			}},
		{name: "2 an opening holding no credit + another supplier's target", want: creditapplication.ErrNotSameParty, line: 0, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				owing := w.openingOf(sup, openingpayable.KindBill, 2000, "")
				return w.applyCmd(sup, creditapplication.SourceOpening, owing.String(), toBill(theirs(w), 1000))
			}},
		{name: "1 a pending debit note + a line not open", want: creditapplication.ErrSourceNotCredit, line: -1, locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourceDebitNote, w.returnNote(sup, 3000).String(), toBill(held(w, sup), 1000))
			}},
		{name: "2 a pending debit note + another supplier's target", want: creditapplication.ErrNotSameParty, line: 0, field: "target_id",
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourceDebitNote, w.returnNote(sup, 3000).String(), toBill(theirs(w), 1000))
			}},
		{name: "a held bill dated after the day it is applied: not open first", want: creditapplication.ErrTargetNotOpen,
			line: 0, field: "target_id", locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				credit := w.openingOn(sup, openingpayable.KindOnAccount, -5000, "", billedOn.AddDate(0, -1, 0))
				cmd := w.applyCmd(sup, creditapplication.SourceOpening, credit.String(), toBill(held(w, sup), 1000))
				cmd.AppliedOn = billedOn.AddDate(0, 0, -1)
				return cmd
			}},
		{name: "an opening that owes nothing, dated after the day it is applied: not open first", want: creditapplication.ErrTargetNotOpen,
			line: 0, field: "target_id", locked: true,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				paid := w.openingOn(sup, openingpayable.KindBill, 2000, "", creditToday)
				require.NoError(w.t, w.openings.Store[paid].ApplyPayment(2000, fixedNow))
				cmd := w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toOpening(paid.String(), 1000))
				cmd.AppliedOn = paidOn
				return cmd
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := newID()
			cmd := tc.cmd(w, sup)

			err := w.applyHandler().Handle(t.Context(), cmd)

			require.ErrorIs(t, err, tc.want)
			if tc.line >= 0 {
				requireLineError(t, err, tc.line, tc.field, tc.want)
			}
			if tc.locked {
				require.Equal(t, []string{"money " + sup}, w.money.log.locks)
			} else {
				require.Empty(t, w.money.log.locks, "an immutable fact is refused before any lock")
			}
			require.Empty(t, w.apps.Rows)
		})
	}
}

// errInsertRefused stands in for a refusal only the payment's insert can make (a unique reference, as the
// customer's receipt has): every other refusal is decided before it.
var errInsertRefused = errors.New("the payment's insert refused it")

// refusingInserts is the payments repository whose insert refuses every payment, counting the inserts tried.
type refusingInserts struct {
	payment.Repository
	adds *int
}

func (r refusingInserts) Add(context.Context, *payment.Payment) error {
	*r.adds++
	return errInsertRefused
}

// Recording a payment decides every refusal before its first write (the number, the payment's insert): a refusal of
// the insert answers last (rows 12 and 13 of the parity table), and an immutable fact is refused before the lock.
func TestRecordPayment_RefusalContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		lines  func(w *world, sup string) []creditapplication.Line
		amount int64
		want   error
		line   int // the refused line, -1 for the payment's own refusal
		field  string
		locked bool
	}{
		{name: "12 another supplier's target + an insert refusal", want: creditapplication.ErrNotSameParty, line: 1, field: "target_id",
			lines: func(w *world, sup string) []creditapplication.Line {
				return []creditapplication.Line{toBill(w.openBillOf(sup, 9000, bill.ReviewNeedsReview, "").String(), 1000),
					toBill(w.openBillOf(newID(), 9000, bill.ReviewOK, "").String(), 1000)}
			}},
		{name: "12 a missing target + an insert refusal", want: openingpayable.ErrNotFound, line: 0, field: "target_id",
			lines: func(*world, string) []creditapplication.Line {
				return []creditapplication.Line{toOpening(newID(), 1000)}
			}},
		{name: "13 a line not open + an insert refusal", want: creditapplication.ErrTargetNotOpen, line: 0, field: "target_id", locked: true,
			lines: func(w *world, sup string) []creditapplication.Line {
				return []creditapplication.Line{toBill(w.openBillOf(sup, 9000, bill.ReviewNeedsReview, "").String(), 1000)}
			}},
		{name: "13 a line over its bill + an insert refusal", want: creditapplication.ErrExceedsOutstanding, line: 1, field: "amount_paise", locked: true,
			lines: func(w *world, sup string) []creditapplication.Line {
				return []creditapplication.Line{toBill(w.openBillOf(sup, 9000, bill.ReviewOK, "").String(), 1000),
					toOpening(w.openingOf(sup, openingpayable.KindBill, 2000, "").String(), 2001)}
			}},
		{name: "13 a line dated before its bill + an insert refusal", want: creditapplication.ErrAppliedBeforeDocument, line: 0, field: "target_id", locked: true,
			lines: func(w *world, sup string) []creditapplication.Line {
				return []creditapplication.Line{toOpening(w.openingOn(sup, openingpayable.KindBill, 2000, "", fixedNow.AddDate(0, 0, 1)).String(), 1000)}
			}},
		{name: "11 applications above the amount + another supplier's target", amount: 1500, want: payment.ErrInvalid, line: -1,
			lines: func(w *world, sup string) []creditapplication.Line {
				return []creditapplication.Line{toBill(w.openBillOf(newID(), 9000, bill.ReviewOK, "").String(), 1000),
					toBill(w.openBillOf(sup, 9000, bill.ReviewOK, "").String(), 1000)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := w.manufacturer(gstinKA)
			adds := 0
			h := command.NewRecordPaymentHandler(w.uow, w.money, w.parties, refusingInserts{w.payments, &adds}, w.apps, w.bills, w.openings,
				w.suppliers, fakeCash{}, w.nums, clock, func() payment.ID { return payment.ID(newID()) }, newAppID)
			amount := tc.amount
			if amount == 0 {
				amount = 10000
			}

			_, err := h.Handle(t.Context(), w.pay(sup, amount, payment.MethodNEFT, tc.lines(w, sup.String())...))

			require.ErrorIs(t, err, tc.want)
			require.NotErrorIs(t, err, errInsertRefused)
			if tc.line >= 0 {
				requireLineError(t, err, tc.line, tc.field, tc.want)
			}
			require.Zero(t, adds, "no payment insert is tried")
			require.Zero(t, w.nums.next[docnumber.KindPayment], "no number is taken")
			if tc.locked {
				require.Equal(t, []string{"money " + sup.String()}, w.money.log.locks)
			} else {
				require.Empty(t, w.money.log.locks, "refused before the supplier's money lock")
			}
		})
	}
}

// When every line can be applied, the insert's own refusal answers, and nothing else was written.
func TestRecordPayment_AnInsertRefusalAnswersLast(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	b := w.openBillOf(sup.String(), 9000, bill.ReviewOK, "")
	adds := 0
	h := command.NewRecordPaymentHandler(w.uow, w.money, w.parties, refusingInserts{w.payments, &adds}, w.apps, w.bills, w.openings,
		w.suppliers, fakeCash{}, w.nums, clock, func() payment.ID { return payment.ID(newID()) }, newAppID)

	_, err := h.Handle(t.Context(), w.pay(sup, 10000, payment.MethodNEFT, toBill(b.String(), 1000)))

	require.ErrorIs(t, err, errInsertRefused)
	require.Equal(t, 1, adds)
	require.EqualValues(t, 9000, w.bills.Bills[b].Outstanding(), "no line is settled before the payment is in")
	require.Empty(t, w.apps.Rows)
}

// M4: no refusal names another supplier: the person may not be allowed to know of it.
func TestApplyCredit_RefusalsNameNoOtherSupplier(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, other := newID(), newID()
	mine := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	for name, cmd := range map[string]command.ApplyCreditCommand{
		"the source": w.applyCmd(sup, creditapplication.SourcePayment, w.advance(other, 10000).String(), toBill(mine.String(), 1000)),
		"a target": w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(mine.String(), 1000),
			toBill(w.openBillOf(other, 9000, bill.ReviewOK, "").String(), 1000)),
	} {
		err := w.applyHandler().Handle(t.Context(), cmd)
		require.ErrorIs(t, err, creditapplication.ErrNotSameParty, name)
		require.NotContains(t, err.Error(), other, name)
	}
}
