package command_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

func (w *world) reverseHandler() command.ReverseCreditApplicationHandler {
	return command.NewReverseCreditApplicationHandler(w.uow, w.apps, w.payments, w.bills, w.openings, w.notes, clock, newAppID)
}

// reverseCmd undoes application id with reason, by w's member, on the business day.
func (w *world) reverseCmd(id creditapplication.ID, reason string) command.ReverseCreditApplicationCommand {
	return command.ReverseCreditApplicationCommand{TenantID: w.tenantID, Author: creditapplication.Author{MembershipID: w.actor},
		ApplicationID: id, Reason: reason, Today: creditToday}
}

// applied applies credit of sup's source to lines and answers the applications written, in line order.
func (w *world) applied(sup string, kind creditapplication.SourceKind, source string, lines ...creditapplication.Line) []creditapplication.ID {
	w.t.Helper()
	before := len(w.apps.Rows)
	require.NoError(w.t, w.applyHandler().Handle(w.t.Context(), w.applyCmd(sup, kind, source, lines...)))
	require.Len(w.t, w.apps.Rows, before+len(lines))
	out := make([]creditapplication.ID, 0, len(lines))
	for _, l := range lines {
		for _, a := range w.apps.Rows {
			if a.SourceID() == source && a.TargetID() == l.TargetID && a.ReversesID() == "" {
				out = append(out, a.ID())
			}
		}
	}
	return out
}

// reversalOf is the entry reversing id, or nil.
func (w *world) reversalOf(id creditapplication.ID) *creditapplication.Application {
	for _, a := range w.apps.Rows {
		if a.ReversesID() == id {
			return a
		}
	}
	return nil
}

func reversedEvents(evs []creditapplication.Event) []creditapplication.Reversed {
	var out []creditapplication.Reversed
	for _, e := range evs {
		if r, ok := e.(creditapplication.Reversed); ok {
			out = append(out, r)
		}
	}
	return out
}

func TestReverseCreditApplication_PutsBothSidesBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	p := w.advance(sup, 10000)
	b := w.openBillOf(sup, 8000, bill.ReviewOK, "")
	app := w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 6000))[0]
	require.EqualValues(t, 4000, w.payments.Payments[p].OnAccountPaise())
	require.EqualValues(t, 2000, w.bills.Bills[b].Outstanding())

	// the business day is a date of its own: past midnight in the company's zone while the clock's UTC date is the day before
	cmd := w.reverseCmd(app, "  applied to the wrong bill ")
	cmd.Today = creditToday.AddDate(0, 0, 1)
	source, err := w.reverseHandler().Handle(t.Context(), cmd)
	require.NoError(t, err)

	require.Equal(t, command.SourceRef{Kind: creditapplication.SourcePayment, ID: p.String()}, source, "the port answers the source")
	require.EqualValues(t, 10000, w.payments.Payments[p].OnAccountPaise(), "the money is on account again")
	require.EqualValues(t, 8000, w.bills.Bills[b].Outstanding(), "the bill owes it again")
	require.Zero(t, w.bills.Bills[b].Paid())
	rev := w.reversalOf(app)
	require.NotNil(t, rev, "a reversing entry, the application kept")
	require.Contains(t, w.apps.Rows, app)
	require.Equal(t, "applied to the wrong bill", rev.Reason())
	require.EqualValues(t, 6000, rev.AmountPaise())
	require.Equal(t, b.String(), rev.TargetID())
	require.Equal(t, creditToday.AddDate(0, 0, 1), rev.AppliedOn(), "applied on the business day")
	require.True(t, fixedNow.Equal(rev.CreatedAt()), "written at the clock's instant")
	require.Equal(t, creditapplication.Author{MembershipID: w.actor}, rev.Author())
	evs := reversedEvents(w.apps.Events)
	require.Len(t, evs, 1)
	require.Equal(t, app, evs[0].ApplicationID)
	require.Equal(t, rev.ID(), evs[0].ReversalID)
}

func TestReverseCreditApplication_DebitNoteReversesTheDebit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	note := w.shortNote(sup, 3000, "")
	b := w.openBillOf(sup, 8000, bill.ReviewOK, "")
	app := w.applied(sup, creditapplication.SourceDebitNote, note.String(), toBill(b.String(), 3000))[0]

	source, err := w.reverseHandler().Handle(t.Context(), w.reverseCmd(app, "wrong bill"))
	require.NoError(t, err)

	require.Equal(t, command.SourceRef{Kind: creditapplication.SourceDebitNote, ID: note.String()}, source)
	require.Zero(t, w.bills.Bills[b].Debited(), "the debit is put back, not a payment")
	require.Zero(t, w.bills.Bills[b].Paid())
	require.EqualValues(t, 8000, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 3000, w.notes.Notes[note].UnappliedPaise(), "the note holds its credit again")
}

func TestReverseCreditApplication_OpeningCreditFromAnOpeningBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	credit := w.openingOf(sup, openingpayable.KindOnAccount, -5000, "")
	owed := w.openingOf(sup, openingpayable.KindBill, 7000, "")
	app := w.applied(sup, creditapplication.SourceOpening, credit.String(), toOpening(owed.String(), 5000))[0]

	source, err := w.reverseHandler().Handle(t.Context(), w.reverseCmd(app, "wrong bill"))
	require.NoError(t, err)

	require.Equal(t, command.SourceRef{Kind: creditapplication.SourceOpening, ID: credit.String()}, source)
	require.Zero(t, w.openings.Store[credit].AppliedPaise())
	require.EqualValues(t, -5000, w.openings.Store[credit].OutstandingPaise())
	require.Zero(t, w.openings.Store[owed].PaidPaise())
	require.EqualValues(t, 7000, w.openings.Store[owed].OutstandingPaise())
}

// Each refusal names its sentinel and adds no entry.
func TestReverseCreditApplication_Refusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cmd  func(w *world, app creditapplication.ID) command.ReverseCreditApplicationCommand
		want error
	}{
		{name: "the reversal of a reversal", want: creditapplication.ErrNotReversible,
			cmd: func(w *world, app creditapplication.ID) command.ReverseCreditApplicationCommand {
				_, err := w.reverseHandler().Handle(w.t.Context(), w.reverseCmd(app, "wrong bill"))
				require.NoError(w.t, err)
				return w.reverseCmd(w.reversalOf(app).ID(), "undo the undo")
			}},
		{name: "a second reversal", want: creditapplication.ErrAlreadyReversed,
			cmd: func(w *world, app creditapplication.ID) command.ReverseCreditApplicationCommand {
				_, err := w.reverseHandler().Handle(w.t.Context(), w.reverseCmd(app, "wrong bill"))
				require.NoError(w.t, err)
				return w.reverseCmd(app, "again")
			}},
		{name: "a blank reason", want: creditapplication.ErrInvalid,
			cmd: func(w *world, app creditapplication.ID) command.ReverseCreditApplicationCommand {
				return w.reverseCmd(app, "  ")
			}},
		{name: "no author", want: creditapplication.ErrInvalid,
			cmd: func(w *world, app creditapplication.ID) command.ReverseCreditApplicationCommand {
				cmd := w.reverseCmd(app, "wrong bill")
				cmd.Author = creditapplication.Author{}
				return cmd
			}},
		{name: "no business day", want: creditapplication.ErrInvalid,
			cmd: func(w *world, app creditapplication.ID) command.ReverseCreditApplicationCommand {
				cmd := w.reverseCmd(app, "wrong bill")
				cmd.Today = time.Time{}
				return cmd
			}},
		{name: "an unknown application", want: creditapplication.ErrNotFound,
			cmd: func(w *world, _ creditapplication.ID) command.ReverseCreditApplicationCommand {
				return w.reverseCmd(newAppID(), "wrong bill")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := newID()
			p := w.advance(sup, 10000)
			b := w.openBillOf(sup, 8000, bill.ReviewOK, "")
			app := w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 6000))[0]
			cmd := tc.cmd(w, app)
			rows, onAccount, owed := len(w.apps.Rows), w.payments.Payments[p].OnAccountPaise(), w.bills.Bills[b].Outstanding()

			_, err := w.reverseHandler().Handle(t.Context(), cmd)
			require.ErrorIs(t, err, tc.want)
			require.Len(t, w.apps.Rows, rows, "a refusal adds no entry")
			// the refusals are all decided before the source moves, so even these fakes (no rollback) stand still
			require.Equal(t, onAccount, w.payments.Payments[p].OnAccountPaise())
			require.Equal(t, owed, w.bills.Bills[b].Outstanding())
		})
	}
}

// racingPayments runs race once, before the payment's row lock is taken: the other writer that got the lock first
// and committed while this one waited.
type racingPayments struct {
	payment.Repository
	race func()
}

func (r *racingPayments) UpdateByID(ctx context.Context, tid tenant.ID, id payment.ID, fn func(*payment.Payment) (bool, error)) error {
	if race := r.race; race != nil {
		r.race = nil
		race()
	}
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// F8: the application is read again once its source is locked. A reversal that commits while this one waits for
// the lock makes this one already_reversed, and the money moves once (never invalid_payment from a second restore).
func TestReverseCreditApplication_ReReadsUnderTheSourceLock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	p := w.advance(sup, 10000)
	b := w.openBillOf(sup, 8000, bill.ReviewOK, "")
	app := w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 6000))[0]
	payments := &racingPayments{Repository: w.payments, race: func() {
		_, err := w.reverseHandler().Handle(t.Context(), w.reverseCmd(app, "the other one"))
		require.NoError(t, err)
	}}
	h := command.NewReverseCreditApplicationHandler(w.uow, w.apps, payments, w.bills, w.openings, w.notes, clock, newAppID)

	_, err := h.Handle(t.Context(), w.reverseCmd(app, "this one"))
	require.ErrorIs(t, err, creditapplication.ErrAlreadyReversed)
	require.EqualValues(t, 10000, w.payments.Payments[p].OnAccountPaise())
	require.EqualValues(t, 8000, w.bills.Bills[b].Outstanding())
	require.Equal(t, "the other one", w.reversalOf(app).Reason())
	require.Len(t, reversedEvents(w.apps.Events), 1)
}

type recordingNotes struct {
	debitnote.Repository
	log *lockLog
}

func (r recordingNotes) UpdateByID(ctx context.Context, tid tenant.ID, id debitnote.ID, fn func(*debitnote.DebitNote) (bool, error)) error {
	r.log.locks = append(r.log.locks, "note "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// A reversal locks in the one settlement order whatever holds the credit: the source (a payment, a debit note, an
// opening credit), then the target.
func TestReverseCreditApplication_LocksTheSourceFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// arrange applies credit of sup and answers the application and the locks a reversal takes, in order
		arrange func(w *world, sup string) (creditapplication.ID, []string)
	}{
		{name: "a payment", arrange: func(w *world, sup string) (creditapplication.ID, []string) {
			p := w.advance(sup, 10000)
			b := w.openBillOf(sup, 8000, bill.ReviewOK, "")
			return w.applied(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 6000))[0],
				[]string{"payment " + p.String(), "bill " + b.String()}
		}},
		{name: "a debit note", arrange: func(w *world, sup string) (creditapplication.ID, []string) {
			note := w.shortNote(sup, 3000, "")
			b := w.openBillOf(sup, 8000, bill.ReviewOK, "")
			return w.applied(sup, creditapplication.SourceDebitNote, note.String(), toBill(b.String(), 3000))[0],
				[]string{"note " + note.String(), "bill " + b.String()}
		}},
		{name: "an opening credit", arrange: func(w *world, sup string) (creditapplication.ID, []string) {
			// the target sorts before the source: the source is still locked first
			ids := []string{newID(), newID()}
			slices.Sort(ids)
			owed := w.openingOf(sup, openingpayable.KindBill, 7000, ids[0])
			credit := w.openingOf(sup, openingpayable.KindOnAccount, -5000, ids[1])
			return w.applied(sup, creditapplication.SourceOpening, credit.String(), toOpening(owed.String(), 5000))[0],
				[]string{"opening " + credit.String(), "opening " + owed.String()}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			app, want := tc.arrange(w, newID())
			log := &lockLog{}
			h := command.NewReverseCreditApplicationHandler(w.uow, w.apps, recordingPayments{w.payments, log}, recordingBills{w.bills, log},
				recordingOpenings{w.openings, log}, recordingNotes{w.notes, log}, clock, newAppID)

			_, err := h.Handle(t.Context(), w.reverseCmd(app, "wrong bill"))
			require.NoError(t, err)
			require.Equal(t, want, log.locks)
		})
	}
}
