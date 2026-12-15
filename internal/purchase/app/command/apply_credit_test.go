package command_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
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
