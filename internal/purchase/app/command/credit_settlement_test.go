package command_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// lockLog records the locks a write takes, in order: the supplier's money lock ("money <supplier>") and the rows
// (their UpdateByID calls).
type lockLog struct{ locks []string }

// recordingMoneyLock is the supplier's money lock, in memory: it records each lock in log.
type recordingMoneyLock struct{ log *lockLog }

func (l recordingMoneyLock) LockMoney(_ context.Context, _ tenancy.ID, supplierID string) error {
	l.log.locks = append(l.log.locks, "money "+supplierID)
	return nil
}

var _ command.MoneyLocker = recordingMoneyLock{}

type recordingPayments struct {
	payment.Repository
	log *lockLog
}

func (r recordingPayments) UpdateByID(ctx context.Context, tid tenancy.ID, id payment.ID, fn func(*payment.Payment) (bool, error)) error {
	r.log.locks = append(r.log.locks, "payment "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

type recordingBills struct {
	bill.Repository
	log *lockLog
}

func (r recordingBills) UpdateByID(ctx context.Context, tid tenancy.ID, id bill.ID, fn func(*bill.Bill) (bool, error)) error {
	r.log.locks = append(r.log.locks, "bill "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

type recordingOpenings struct {
	openingpayable.Repository
	log *lockLog
}

func (r recordingOpenings) UpdateByID(ctx context.Context, tid tenancy.ID, id openingpayable.ID, fn func(*openingpayable.OpeningPayable) (bool, error)) error {
	r.log.locks = append(r.log.locks, "opening "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

// recordingApply is the apply handler over w's repositories, every lock recorded in log.
func (w *world) recordingApply(log *lockLog) command.ApplyCreditHandler {
	return command.NewApplyCreditHandler(w.uow, recordingMoneyLock{log}, w.parties, w.apps, recordingPayments{w.payments, log}, recordingBills{w.bills, log},
		recordingOpenings{w.openings, log}, recordingNotes{w.notes, log}, clock, newAppID)
}

// One lock per supplier: the party's money lock first, then the source, then the targets in the order the request
// names them. No row order is needed: only one money write of a supplier runs at a time.
func TestApplyCredit_LocksTheSupplierThenItsRowsInRequestOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	o1 := w.openingOf(sup, openingpayable.KindBill, 9000, "")
	b2 := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	b9 := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	p := w.advance(sup, 10000)
	log := &lockLog{}

	require.NoError(t, w.recordingApply(log).Handle(t.Context(), w.applyCmd(sup, creditapplication.SourcePayment, p.String(),
		toOpening(o1.String(), 1000), toBill(b9.String(), 1000), toBill(b2.String(), 1000))))

	require.Equal(t, []string{"money " + sup, "payment " + p.String(), "opening " + o1.String(), "bill " + b9.String(), "bill " + b2.String()}, log.locks)
}

// A credit opening (an on-account payment, or an entry imported below zero) is never a target: named as one it is
// refused target_not_open, ahead of its date (named with an applied_on before it, it still answers target_not_open).
// It is judged under its row lock, which the supplier's lock makes safe (the transaction's rollback is the
// integration tests' to prove).
func TestApplyCredit_ACreditOpeningNamedAsATargetIsRefused(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]openingpayable.Kind{
		"an on-account payment": openingpayable.KindOnAccount,
		"an opening advance":    openingpayable.KindBill,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := newID()
			credit := w.openingOn(sup, kind, -3000, "", creditToday)
			b := w.openBillOf(sup, 9000, bill.ReviewOK, "")
			p := w.advance(sup, 10000)
			cmd := w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 1000), toOpening(credit.String(), 1000))
			cmd.AppliedOn = creditToday.AddDate(0, 0, -1) // before the credit's own date: the class answers first

			err := w.applyHandler().Handle(t.Context(), cmd)

			requireLineError(t, err, 1, "target_id", creditapplication.ErrTargetNotOpen)
		})
	}
}

// A write never locks a row of another supplier: a source or a target of another supplier is refused not_same_party
// from an unlocked read (a row's supplier never changes) before the write takes any lock, its own supplier's money
// lock included (the refusal contract: immutable facts first). Were it locked, two writers each naming the other's
// row would wait for each other.
func TestApplyCredit_ARowOfAnotherSupplierIsNeverLocked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// arrange answers the command, of sup, naming a row of other
		arrange func(w *world, sup, other string) command.ApplyCreditCommand
		index   int // the refused line; -1 is the source
	}{
		{name: "the source", index: -1, arrange: func(w *world, sup, other string) command.ApplyCreditCommand {
			p := w.advance(other, 10000)
			b := w.openBillOf(sup, 9000, bill.ReviewOK, "")
			return w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toBill(b.String(), 1000))
		}},
		{name: "a bill", index: 1, arrange: func(w *world, sup, other string) command.ApplyCreditCommand {
			p := w.advance(sup, 10000)
			mine, theirs := w.openBillOf(sup, 9000, bill.ReviewOK, ""), w.openBillOf(other, 9000, bill.ReviewOK, "")
			return w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toBill(mine.String(), 1000), toBill(theirs.String(), 1000))
		}},
		{name: "an opening bill", index: 0, arrange: func(w *world, sup, other string) command.ApplyCreditCommand {
			p := w.advance(sup, 10000)
			theirs := w.openingOf(other, openingpayable.KindBill, 9000, "")
			return w.applyCmd(sup, creditapplication.SourcePayment, p.String(), toOpening(theirs.String(), 1000))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := newID()
			cmd := tc.arrange(w, sup, newID())
			log := &lockLog{}

			err := w.recordingApply(log).Handle(t.Context(), cmd)

			if tc.index < 0 {
				require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
			} else {
				requireLineError(t, err, tc.index, "target_id", creditapplication.ErrNotSameParty)
			}
			require.Empty(t, log.locks, "refused before any lock")
		})
	}
}

// A payment entered with its applications takes its supplier's money lock first, then each target in the order the
// request names them.
func TestRecordPayment_LocksTheSupplierFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	o := w.openingOf(sup.String(), openingpayable.KindBill, 9000, "")
	b := w.openBillOf(sup.String(), 9000, bill.ReviewOK, "")
	log := &lockLog{}
	h := command.NewRecordPaymentHandler(w.uow, recordingMoneyLock{log}, w.parties, w.payments, w.apps, recordingBills{w.bills, log}, recordingOpenings{w.openings, log},
		w.suppliers, fakeCash{}, w.nums, clock, func() payment.ID { return payment.ID(newID()) }, newAppID)
	cmd := w.pay(sup, 5000, payment.MethodNEFT, toOpening(o.String(), 2000), toBill(b.String(), 3000))
	cmd.PaidOn = creditToday

	_, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, []string{"money " + sup.String(), "opening " + o.String(), "bill " + b.String()}, log.locks)
}

// A debit note takes its supplier's money lock before the bill whose outstanding it lowers.
func TestIssueDebitNote_LocksTheSupplierFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	log := &lockLog{}
	h := command.NewIssueDebitNoteHandler(w.uow, recordingMoneyLock{log}, w.notes, recordingBills{w.bills, log}, w.receipts, w.suppliers,
		fakeCompany{state: "29"}, w.quarantine, w.nums, clock, func() debitnote.ID { return debitnote.ID(newID()) })

	_, err := h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonShort, Lines: []command.DebitNoteLine{{BillLineNo: 1, Qty: 2}}})
	require.NoError(t, err)
	require.Equal(t, []string{"money " + sup.String(), "bill " + b.String()}, log.locks)
}

// Inventory's answers to a goods return move money (a note naming no bill gains its credit when issued; a failed
// note gives its bill the debit back), so each takes the note's supplier's money lock before the note.
func TestDebitNoteOutcomes_LockTheSupplierFirst(t *testing.T) {
	t.Parallel()
	t.Run("issued", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		id, _ := w.returnedNote()
		sup := w.notes.Notes[id].SupplierID()
		log := &lockLog{}
		h := command.NewIssueDebitNoteOnReturnHandler(w.uow, recordingMoneyLock{log}, recordingNotes{w.notes, log}, clock)

		require.NoError(t, h.Handle(t.Context(), command.IssueDebitNoteOnReturnCommand{TenantID: w.tenantID, NoteID: id}))
		require.Equal(t, []string{"money " + sup, "note " + id.String()}, log.locks)
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		id, b := w.returnedNote()
		sup := w.notes.Notes[id].SupplierID()
		log := &lockLog{}
		h := command.NewFailDebitNoteHandler(w.uow, recordingMoneyLock{log}, recordingNotes{w.notes, log}, recordingBills{w.bills, log}, clock)

		require.NoError(t, h.Handle(t.Context(), command.FailDebitNoteCommand{TenantID: w.tenantID, NoteID: id,
			Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: w.batchOf(b)}}))
		require.Equal(t, []string{"money " + sup, "note " + id.String(), "bill " + b.String()}, log.locks)
	})
}

// A number fill that another opening bill of the supplier holds on that date is refused from an unlocked read, before
// the entry is locked: a non-money write on a money row never waits on the unique index while it holds the row.
func TestFillOpeningPayableNumber_RefusesADuplicateBeforeItsLock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	billOf := func(number string) openingpayable.ID {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(newID()), TenantID: w.tenantID, SupplierID: sup,
			Kind: openingpayable.KindBill, Number: number, BillDate: billedOn, OpenPaise: 9000, ImportID: newID(), Actor: w.actor, Now: fixedNow})
		require.NoError(t, err)
		require.NoError(t, w.openings.AddMany(t.Context(), w.tenantID, []*openingpayable.OpeningPayable{o}))
		return o.ID()
	}
	billOf("SB-1")
	gap := billOf("")
	log := &lockLog{}
	h := command.NewFillOpeningPayableNumberHandler(recordingOpenings{w.openings, log}, clock)

	err := h.Handle(t.Context(), command.FillOpeningPayableNumberCommand{TenantID: w.tenantID, OpeningPayableID: gap, Number: " SB-1 "})
	require.ErrorIs(t, err, openingpayable.ErrDuplicate)
	require.Empty(t, log.locks, "the duplicate is refused before the entry's lock")

	require.NoError(t, h.Handle(t.Context(), command.FillOpeningPayableNumberCommand{TenantID: w.tenantID, OpeningPayableID: gap, Number: "SB-2"}))
	require.Equal(t, []string{"opening " + gap.String()}, log.locks)
}

// countingParties counts the reads of the targets' suppliers.
type countingParties struct {
	command.TargetPartyReader
	reads *int
}

func (c countingParties) TargetParties(ctx context.Context, tid tenancy.ID, billIDs, openingIDs []string) (map[string]string, map[string]string, error) {
	*c.reads++
	return c.TargetPartyReader.TargetParties(ctx, tid, billIDs, openingIDs)
}

// unreadBills fails the test on any read of a whole bill: the targets' suppliers come from one batched read.
type unreadBills struct {
	bill.Repository
	t *testing.T
}

func (r unreadBills) GetByID(context.Context, tenancy.ID, bill.ID) (*bill.Bill, error) {
	r.t.Error("a whole bill was read before its lock")
	return nil, bill.ErrNotFound
}

// M3 (lane A review): a write's targets' suppliers are read once, all of them in one read, never a whole bill per line.
func TestApplyCredit_ReadsTheTargetsSuppliersOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	b1, b2 := w.openBillOf(sup, 9000, bill.ReviewOK, ""), w.openBillOf(sup, 9000, bill.ReviewOK, "")
	o := w.openingOf(sup, openingpayable.KindBill, 9000, "")
	p := w.advance(sup, 10000)
	reads := 0
	h := command.NewApplyCreditHandler(w.uow, w.money, countingParties{w.parties, &reads}, w.apps, w.payments, unreadBills{w.bills, t}, w.openings,
		w.notes, clock, newAppID)

	require.NoError(t, h.Handle(t.Context(), w.applyCmd(sup, creditapplication.SourcePayment, p.String(),
		toBill(b1.String(), 1000), toOpening(o.String(), 1000), toBill(b2.String(), 1000))))
	require.Equal(t, 1, reads)
}

// A handler without its target-party reader is refused at construction, as every other required dependency is.
func TestNewApplyCreditHandler_RefusesANilTargetPartyReader(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	require.PanicsWithValue(t, "command: NewApplyCreditHandler parties is required", func() {
		command.NewApplyCreditHandler(w.uow, w.money, nil, w.apps, w.payments, w.bills, w.openings, w.notes, clock, newAppID)
	})
}

func TestNewRecordPaymentHandler_RefusesANilTargetPartyReader(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	require.PanicsWithValue(t, "command: NewRecordPaymentHandler parties is required", func() {
		command.NewRecordPaymentHandler(w.uow, w.money, nil, w.payments, w.apps, w.bills, w.openings, w.suppliers, fakeCash{}, w.nums, clock,
			func() payment.ID { return payment.ID(newID()) }, newAppID)
	})
}

// countingTargets counts the reads of the targets' balances.
type countingTargets struct {
	commandtest.FakeTargetParties
	reads *int
}

func (c countingTargets) TargetBalances(ctx context.Context, tid tenancy.ID, billIDs, openingIDs []string) (map[string]bill.Balance, map[string]openingpayable.Balance, error) {
	*c.reads++
	return c.FakeTargetParties.TargetBalances(ctx, tid, billIDs, openingIDs)
}

// unreadOpenings fails the test on any read of a whole opening payable outside its lock.
type unreadOpenings struct {
	openingpayable.Repository
	t *testing.T
}

func (r unreadOpenings) GetByID(context.Context, tenancy.ID, openingpayable.ID) (*openingpayable.OpeningPayable, error) {
	r.t.Error("a whole opening payable was read outside its lock")
	return nil, openingpayable.ErrNotFound
}

// I1 (lane RC review): a payment's check of its lines before its first write reads every target's balance in one
// read under the supplier's money lock, never a whole bill or opening per line.
func TestRecordPayment_ChecksItsTargetsInOneRead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	b1, b2 := w.openBillOf(sup.String(), 9000, bill.ReviewOK, ""), w.openBillOf(sup.String(), 9000, bill.ReviewOK, "")
	o := w.openingOf(sup.String(), openingpayable.KindBill, 9000, "")
	reads := 0
	h := command.NewRecordPaymentHandler(w.uow, w.money, countingTargets{w.parties, &reads}, w.payments, w.apps, unreadBills{w.bills, t},
		unreadOpenings{w.openings, t}, w.suppliers, fakeCash{}, w.nums, clock, func() payment.ID { return payment.ID(newID()) }, newAppID)

	_, err := h.Handle(t.Context(), w.pay(sup, 10000, payment.MethodNEFT, toBill(b1.String(), 1000), toOpening(o.String(), 1000), toBill(b2.String(), 1000)))
	require.NoError(t, err)
	require.Equal(t, 1, reads)
	require.EqualValues(t, 8000, w.bills.Bills[b1].Outstanding())

	_, err = h.Handle(t.Context(), w.pay(sup, 10000, payment.MethodNEFT, toBill(b1.String(), 8001)))
	requireLineError(t, err, 0, "amount_paise", creditapplication.ErrExceedsOutstanding)
	require.Equal(t, 2, reads, "one read per write, the refused one too")
}
