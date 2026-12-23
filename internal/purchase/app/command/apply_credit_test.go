package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/stretchr/testify/require"
	"slices"
	"testing"
	"time"
)

// creditToday is the company's business day in the apply-credit tests; the documents are dated before it.
var (
	creditToday = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	paidOn      = time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	billedOn    = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
)

func newAppID() creditapplication.ID { return creditapplication.ID(newID()) }

func (w *world) applyHandler() command.ApplyCreditHandler {
	return command.NewApplyCreditHandler(w.uow, w.money, w.parties, w.apps, w.payments, w.bills, w.openings, w.notes, clock, newAppID)
}

// applyCmd applies credit of sup's source to lines on the business day (AppliedOn left to default).
func (w *world) applyCmd(sup string, kind creditapplication.SourceKind, source string, lines ...creditapplication.Line) command.ApplyCreditCommand {
	return command.ApplyCreditCommand{TenantID: w.tenantID, Author: creditapplication.Author{MembershipID: w.actor}, PartyID: sup,
		SourceKind: kind, SourceID: source, Today: creditToday, Lines: lines}
}

// advance records a payment of amount to sup, paid on paidOn, all of it on account.
func (w *world) advance(sup string, amount int64) payment.ID {
	w.t.Helper()
	p, err := payment.New(payment.NewInput{ID: payment.ID(newID()), TenantID: w.tenantID, NumberSeq: 1, Actor: w.actor, SupplierID: sup,
		AmountPaise: amount, Method: payment.MethodNEFT, PaidOn: paidOn, Now: fixedNow})
	require.NoError(w.t, err)
	require.NoError(w.t, w.payments.Add(w.t.Context(), p))
	return p.ID()
}

// openBillOf stands a bill of sup dated billedOn owing outstanding, with id (newID() when empty) and the given review.
func (w *world) openBillOf(sup string, outstanding int64, review bill.Review, id string) bill.ID {
	w.t.Helper()
	if id == "" {
		id = newID()
	}
	b := bill.UnmarshalFromDB(bill.Snapshot{ID: bill.ID(id), TenantID: w.tenantID, NumberSeq: 1, SupplierID: sup, InvoiceNo: "INV/" + id[28:],
		BillDate: billedOn, DueOn: billedOn.AddDate(0, 0, 30), Review: review, Taxable: outstanding, Outstanding: outstanding,
		CreatedAt: fixedNow, UpdatedAt: fixedNow, CreatedBy: w.actor})
	w.bills.Bills[b.ID()] = b
	return b.ID()
}

// openingOf posts an opening payable of sup open by open (negative: a credit), dated billedOn, with id
// (newID() when empty).
func (w *world) openingOf(sup string, kind openingpayable.Kind, open int64, id string) openingpayable.ID {
	w.t.Helper()
	return w.openingOn(sup, kind, open, id, billedOn)
}

// openingOn is openingOf dated on.
func (w *world) openingOn(sup string, kind openingpayable.Kind, open int64, id string, on time.Time) openingpayable.ID {
	w.t.Helper()
	if id == "" {
		id = newID()
	}
	o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(id), TenantID: w.tenantID, SupplierID: sup, Kind: kind,
		Number: "OLD-" + id[28:], BillDate: on, OpenPaise: open, ImportID: newID(), Actor: w.actor, Now: fixedNow})
	require.NoError(w.t, err)
	require.NoError(w.t, w.openings.AddMany(w.t.Context(), w.tenantID, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

// shortNote issues at once a short-supply debit note of sup for amount (no GST), naming billID ("" for none).
func (w *world) shortNote(sup string, amount int64, billID string) debitnote.ID {
	w.t.Helper()
	d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(newID()), TenantID: w.tenantID, NumberSeq: 1, Actor: w.actor, SupplierID: sup,
		BillID: billID, Reason: debitnote.ReasonShort, Now: fixedNow,
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 1, RatePaise: amount, GSTRateBps: 0}}})
	require.NoError(w.t, err)
	require.NoError(w.t, w.notes.Add(w.t.Context(), d))
	return d.ID()
}

// returnNote records a goods return of sup for amount: pending until Inventory sends the units back.
func (w *world) returnNote(sup string, amount int64) debitnote.ID {
	w.t.Helper()
	d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(newID()), TenantID: w.tenantID, NumberSeq: 1, Actor: w.actor, SupplierID: sup,
		Reason: debitnote.ReasonExpired, Now: fixedNow,
		Lines: []debitnote.LineInput{{Description: "expired", ProductID: newID(), BatchID: newID(), Qty: 1, RatePaise: amount, GSTRateBps: 0}}})
	require.NoError(w.t, err)
	require.NoError(w.t, w.notes.Add(w.t.Context(), d))
	return d.ID()
}

func requireLineError(t *testing.T, err error, index int, field string, sentinel error) {
	t.Helper()
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, index, le.Index, "the line's index in the request")
	require.Equal(t, field, le.Field)
	require.ErrorIs(t, err, sentinel)
}

func TestApplyCredit_PaymentToTwoBills(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	p := w.advance(sup, 10000)
	b1, b2 := w.openBillOf(sup, 6000, bill.ReviewOK, ""), w.openBillOf(sup, 8000, bill.ReviewOK, "")

	require.NoError(t, w.applyHandler().Handle(t.Context(), w.applyCmd(sup, creditapplication.SourcePayment, p.String(),
		toBill(b1.String(), 6000), toBill(b2.String(), 4000))))

	require.Zero(t, w.payments.Payments[p].OnAccountPaise())
	require.Zero(t, w.bills.Bills[b1].Outstanding())
	require.EqualValues(t, 4000, w.bills.Bills[b2].Outstanding())
	require.EqualValues(t, 4000, w.bills.Bills[b2].Paid(), "money from a payment is paid")
	require.Equal(t, 1, w.apps.Batches)
	require.Len(t, w.apps.Rows, 2)
	for _, a := range w.apps.Rows {
		require.Equal(t, creditapplication.SourcePayment, a.SourceKind())
		require.Equal(t, p.String(), a.SourceID())
		require.Equal(t, sup, a.PartyID())
		require.Equal(t, creditToday, a.AppliedOn(), "applied_on defaults to the business day")
		require.Equal(t, w.actor, a.Author().MembershipID)
	}
}

func TestApplyCredit_DebitNoteCountsAsDebited(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	note := w.shortNote(sup, 3000, "")
	require.EqualValues(t, 3000, w.notes.Notes[note].UnappliedPaise())
	b := w.openBillOf(sup, 8000, bill.ReviewOK, "")

	require.NoError(t, w.applyHandler().Handle(t.Context(), w.applyCmd(sup, creditapplication.SourceDebitNote, note.String(), toBill(b.String(), 3000))))

	require.EqualValues(t, 3000, w.bills.Bills[b].Debited())
	require.Zero(t, w.bills.Bills[b].Paid())
	require.EqualValues(t, 5000, w.bills.Bills[b].Outstanding())
	require.Zero(t, w.notes.Notes[note].UnappliedPaise())
	require.Len(t, w.apps.Rows, 1)
}

func TestApplyCredit_OpeningCreditToOpeningBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	credit := w.openingOf(sup, openingpayable.KindOnAccount, -5000, "")
	owed := w.openingOf(sup, openingpayable.KindBill, 7000, "")

	require.NoError(t, w.applyHandler().Handle(t.Context(), w.applyCmd(sup, creditapplication.SourceOpening, credit.String(), toOpening(owed.String(), 5000))))

	require.Zero(t, w.openings.Store[credit].OutstandingPaise())
	require.EqualValues(t, 5000, w.openings.Store[credit].AppliedPaise())
	require.EqualValues(t, 2000, w.openings.Store[owed].OutstandingPaise())
	require.EqualValues(t, 5000, w.openings.Store[owed].PaidPaise())
	require.Len(t, w.apps.Rows, 1)
}

// Each refusal names its sentinel (a line's refusal in a settlement.LineError with the line's index in the request)
// and writes no application. That nothing else changed is the integration test's to prove
// (TestApplyCredit_RefusalWritesNothing): these fakes have no rollback.
func TestApplyCredit_Refusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cmd  func(w *world, sup string) command.ApplyCreditCommand
		want error
		// line, when set, is the refused line: its index and field
		line  *settlement.LineError
		notIs error
	}{
		{name: "more than is on account", want: creditapplication.ErrExceedsCredit,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(),
					toBill(w.openBillOf(sup, 8000, bill.ReviewOK, "").String(), 6000), toBill(w.openBillOf(sup, 8000, bill.ReviewOK, "").String(), 4001))
			}},
		{name: "line 1 of another supplier", want: creditapplication.ErrNotSameParty, line: &settlement.LineError{Index: 1, Field: "target_id"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				// the foreign bill sorts first, so a sorted index would be 0
				ids := []string{newID(), newID()}
				slices.Sort(ids)
				foreign := w.openBillOf(newID(), 5000, bill.ReviewOK, ids[0])
				own := w.openBillOf(sup, 5000, bill.ReviewOK, ids[1])
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(),
					toBill(own.String(), 1000), toBill(foreign.String(), 1000))
			}},
		{name: "a bill held for review", want: creditapplication.ErrTargetNotOpen, line: &settlement.LineError{Index: 0, Field: "target_id"},
			notIs: bill.ErrNeedsReview,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourceDebitNote, w.shortNote(sup, 3000, "").String(),
					toBill(w.openBillOf(sup, 8000, bill.ReviewNeedsReview, "").String(), 1000))
			}},
		{name: "a bill paid in full", want: creditapplication.ErrTargetNotOpen, line: &settlement.LineError{Index: 0, Field: "target_id"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(w.openBillOf(sup, 0, bill.ReviewOK, "").String(), 1))
			}},
		{name: "an opening that owes nothing", want: creditapplication.ErrTargetNotOpen, line: &settlement.LineError{Index: 0, Field: "target_id"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(),
					toOpening(w.openingOf(sup, openingpayable.KindOnAccount, -3000, "").String(), 1000))
			}},
		{name: "more than the bill owes", want: creditapplication.ErrExceedsOutstanding, line: &settlement.LineError{Index: 0, Field: "amount_paise"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 6001))
			}},
		{name: "more than the opening owes", want: creditapplication.ErrExceedsOutstanding, line: &settlement.LineError{Index: 0, Field: "amount_paise"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(),
					toOpening(w.openingOf(sup, openingpayable.KindBill, 2000, "").String(), 2001))
			}},
		{name: "a bill that is not there", want: bill.ErrNotFound, line: &settlement.LineError{Index: 0, Field: "target_id"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(newID(), 1000))
			}},
		{name: "an opening that is not there", want: openingpayable.ErrNotFound, line: &settlement.LineError{Index: 0, Field: "target_id"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toOpening(newID(), 1000))
			}},
		{name: "applied before the bill's date", want: creditapplication.ErrAppliedBeforeDocument, line: &settlement.LineError{Index: 0, Field: "target_id"},
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				// an opening credit dated a month before the bill
				opening := w.openingOn(sup, openingpayable.KindOnAccount, -5000, "", billedOn.AddDate(0, -1, 0))
				cmd := w.applyCmd(sup, creditapplication.SourceOpening, opening.String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
				cmd.AppliedOn = billedOn.AddDate(0, 0, -1)
				return cmd
			}},
		{name: "a source of another supplier", want: creditapplication.ErrNotSameParty,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(newID(), 10000).String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
			}},
		{name: "applied before the payment was made", want: creditapplication.ErrAppliedBeforeDocument,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				cmd := w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
				cmd.AppliedOn = paidOn.AddDate(0, 0, -1)
				return cmd
			}},
		{name: "applied after the business day", want: creditapplication.ErrInvalid,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				cmd := w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
				cmd.AppliedOn = creditToday.AddDate(0, 0, 1)
				return cmd
			}},
		{name: "a pending debit note", want: creditapplication.ErrSourceNotCredit,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourceDebitNote, w.returnNote(sup, 3000).String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
			}},
		{name: "a cancelled payment", want: creditapplication.ErrSourceNotCredit,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				p := w.advance(sup, 10000)
				require.NoError(w.t, w.payments.Payments[p].Cancel("keyed twice", creditapplication.Author{MembershipID: w.actor}, fixedNow))
				return w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
			}},
		{name: "a payment that is not there", want: payment.ErrNotFound,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, newID(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
			}},
		{name: "no lines", want: creditapplication.ErrInvalid,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, creditapplication.SourcePayment, w.advance(sup, 10000).String())
			}},
		{name: "an unknown source kind", want: creditapplication.ErrInvalid,
			cmd: func(w *world, sup string) command.ApplyCreditCommand {
				return w.applyCmd(sup, "cheque", w.advance(sup, 10000).String(), toBill(w.openBillOf(sup, 6000, bill.ReviewOK, "").String(), 1000))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			err := w.applyHandler().Handle(t.Context(), tc.cmd(w, newID()))
			require.ErrorIs(t, err, tc.want)
			if tc.line != nil {
				requireLineError(t, err, tc.line.Index, tc.line.Field, tc.want)
			}
			if tc.notIs != nil {
				require.NotErrorIs(t, err, tc.notIs)
			}
			require.Empty(t, w.apps.Rows, "a refusal writes no application")
			require.Zero(t, w.apps.Batches)
		})
	}
}

// A debit note holds credit only once issued and only when it names no bill: pending, failed or naming a bill it
// is no source (Review Focus 4).
func TestApplyCredit_PendingDebitNoteIsNoSource(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	b := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	pending := w.returnNote(sup, 3000)
	failed := w.returnNote(sup, 3000)
	require.NoError(t, w.notes.Notes[failed].Fail(debitnote.Failure{Code: debitnote.FailureBatchNotFound, BatchID: newID()}, fixedNow))
	onBill := w.shortNote(sup, 3000, w.openBillOf(sup, 9000, bill.ReviewOK, "").String())
	for name, note := range map[string]debitnote.ID{"pending": pending, "failed": failed, "naming a bill": onBill} {
		err := w.applyHandler().Handle(t.Context(), w.applyCmd(sup, creditapplication.SourceDebitNote, note.String(), toBill(b.String(), 1000)))
		require.ErrorIs(t, err, creditapplication.ErrSourceNotCredit, name)
	}
	require.EqualValues(t, 9000, w.bills.Bills[b].Outstanding())
	require.Empty(t, w.apps.Rows)

	require.NoError(t, w.notes.Notes[pending].Issue(fixedNow))
	require.NoError(t, w.applyHandler().Handle(t.Context(), w.applyCmd(sup, creditapplication.SourceDebitNote, pending.String(), toBill(b.String(), 1000))),
		"issued, the goods return holds its amount")
	require.EqualValues(t, 1000, w.bills.Bills[b].Debited())
}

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
