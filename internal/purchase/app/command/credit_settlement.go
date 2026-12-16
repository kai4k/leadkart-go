package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// creditSettlement moves the targets of a write that sets a supplier's credit against what the company owes it (the
// apply-credit spec 2026-12-14), or undoes such a setting: each bill and opening payable a line or an application
// names, under that row's lock. The source's own move (its UseCredit or RestoreCredit under its lock) and the entries'
// insert are the caller's ([ApplyCreditHandler], [RecordPaymentHandler], [ReverseCreditApplicationHandler],
// [CancelPaymentHandler]); all of it runs in the caller's one tenant transaction, under the supplier's money lock the
// caller took first, so a refusal rolls every move back.
//
// # Locks: one per supplier
//
// The rule (owner 2026-12-15): one write = one tenant transaction in one module, changing one aggregate under one
// lock. A supplier's money is one aggregate: its payments, the credit applications and their reversals, its bills'
// paid, debited and outstanding, its debit notes' credit not yet applied and its opening payables' settlement. Lock
// kinds: P is a supplier's money lock ([MoneyLocker]); M is a money row of one supplier (a bill, a payment, a debit
// note, an opening payable), locked by its repository's UpdateByID; N is a non-money row (a goods receipt, a purchase
// order, a supplier, a material, a challan); K is a document counter (company-wide).
//
//   - R1. A money write takes exactly one P, as the first lock of its transaction, before any M or K. The writers:
//     [RecordPaymentHandler], [ApplyCreditHandler], [ReverseCreditApplicationHandler], [CancelPaymentHandler],
//     [IssueDebitNoteHandler], [IssueDebitNoteOnReturnHandler], [FailDebitNoteHandler]. The supplier comes from the
//     command, or from an unlocked read of a column that never changes (an application's party, a payment's or a
//     note's supplier).
//   - R2. A writer under P(S) locks only rows of S: before it takes P, the source is read unlocked
//     ([ApplyCreditHandler]) and the targets' suppliers in one read ([TargetPartyReader],
//     [creditSettlement.refuseOtherTargets]), and a row of another supplier is refused not_same_party before any
//     lock. A row's supplier is never written after its insert (no statement sets it, and the opening guard trigger
//     refuses it on an opening) and a row is never deleted, so the read cannot be stale.
//   - R3. M rows change money only under their supplier's P: the repositories check it on every insert of a payment,
//     a credit application or a debit note and on every change of a money column, and refuse one made without it. The
//     exception is a non-money write on an M row (a bill's review, an opening's number, a debit note's credit-note
//     reference or its resend): it holds that one row and waits for nothing else. The opening number fill makes sure
//     of that: it refuses a number another opening of the supplier holds on that date from an unlocked read before it
//     takes its row ([FillOpeningPayableNumberHandler]): a duplicate already committed is refused before the row lock.
//     A duplicate committed after that read is still refused by the unique index (the same 409). One narrow
//     three-writer deadlock remains possible and is accepted: a third writer fills O1 with the number and commits
//     after the fill F's read, a money write W then rewrites O1 under its P and names O2, while F already holds O2.
//     The cost is one aborted write, which can be retried.
//   - R4. A money write takes its M rows in any order: its source and targets as the request names them, a row it
//     already holds again without waiting (a cancellation whose payment has two applications against one bill).
//   - R5. Nothing holding a P waits for an N. A money write's inserts name the supplier (a payment's, an application's,
//     a debit note's foreign key) and take its foreign key's KEY SHARE on the supplier row; a supplier edit locks that
//     row FOR NO KEY UPDATE, which KEY SHARE does not conflict with, so the insert never waits for the edit.
//
// Posting a bill and importing openings take no P: they only insert new rows. An insert changes no balance that
// exists (each new row carries its own), and a money write sees the row only once its transaction has committed, so
// there is no read of it to keep consistent and no row lock for anyone to wait on. A bulk writer that settles many of
// one supplier's documents (the import's "apply oldest first for every party", plan 3) runs one transaction per
// supplier, each taking that supplier's P first: never two P at once.
//
// # Why this cannot deadlock
//
// A cycle of waits needs every transaction in it to wait while it holds a lock another one in it waits for.
//
//   - A transaction waiting for a P holds no lock (R1: the P is its first), so no wait for a P is in a cycle.
//   - A money writer waiting for a K (a payment's or a debit note's number) holds only its P (its rows come after the
//     number), which only waits for a P can want: in no cycle either.
//   - A writer under P(S) waiting for a row waits only for a row of S (R2), held either by itself (no wait) or by a
//     non-money writer (R3), which waits for nothing and so is in no cycle; it never waits for a supplier row (R5).
//
// So no money write is in a cycle; the writers of no money (receipts, orders, challans, a bill's posting, a supplier
// edit) never wait for a P or for a money writer and keep their own order. Two money writers of one supplier queue on
// its P; two suppliers never wait for each other's money (adapters/money_lock_integration_test.go proves both).
//
// # Refusal order: one contract with the customer's credit
//
// Customers and suppliers share one settlement sheet, so a broken request answers the same refusal in purchase as in
// orders. The first met answers:
//
//  1. immutable facts, from unlocked reads before P (R2): the source not there, then another supplier's; then each
//     target in request order, not there, then another supplier's ([creditSettlement.refuseOtherTargets]);
//  2. the source's state, under P: applied before its date, source_not_credit, exceeds_credit on the lines' sum (a
//     new payment's own fields, applications above its amount included, are decided by the command before any read);
//  3. each line in request order, under P: target_not_open, applied_before_document, exceeds_outstanding
//     ([billRefusal], [openingRefusal]; [creditSettlement.check] before a write, [creditSettlement.apply] under the
//     target's row lock).
//
// Recording a payment decides all of it before its first write (its number, its row): only a refusal its insert alone
// can make answers after them.
type creditSettlement struct {
	bills    bill.Repository
	openings openingpayable.Repository
	// parties reads the targets' suppliers before the money lock (R2, [creditSettlement.refuseOtherTargets]); a
	// reversal's targets are always its application's party's
	parties TargetPartyReader
	// balances reads the targets' balances under the money lock, in one read ([creditSettlement.check]); only a write
	// that checks its lines before its first write needs it ([RecordPaymentHandler])
	balances TargetBalanceReader
}

// refuseOtherTargets refuses, before the supplier's money lock (R2) and from one read of every target's supplier, the
// first line in request order whose target is not there or is another supplier's: a row's supplier never changes and
// a row is never deleted, so the refusal stands under the lock too. A line is refused with a [*settlement.LineError]
// on target_id carrying the line's index in the request: bill.ErrNotFound or openingpayable.ErrNotFound, or
// [creditapplication.ErrNotSameParty]. Every target a later step locks is then of the party.
func (s creditSettlement) refuseOtherTargets(ctx context.Context, tid tenant.ID, partyID string, lines []creditapplication.Line) error {
	if len(lines) == 0 {
		return nil
	}
	billIDs, openingIDs := targetIDs(lines)
	billParties, openingParties, err := s.parties.TargetParties(ctx, tid, billIDs, openingIDs)
	if err != nil {
		return err
	}
	for i, l := range lines {
		parties, notFound := billParties, bill.ErrNotFound
		if l.TargetKind == creditapplication.TargetOpening {
			parties, notFound = openingParties, openingpayable.ErrNotFound
		}
		supplierID, ok := parties[l.TargetID]
		if !ok {
			return &settlement.LineError{Index: i, Field: "target_id", Err: fmt.Errorf("%w: %s", notFound, l.TargetID)}
		}
		if supplierID != partyID {
			// the text names no supplier: the person may not be allowed to know of the other one
			return &settlement.LineError{Index: i, Field: "target_id", Err: fmt.Errorf("%w: the target belongs to another supplier", creditapplication.ErrNotSameParty)}
		}
	}
	return nil
}

// targetIDs splits the lines' targets into the bills and the opening payables they name, in request order.
func targetIDs(lines []creditapplication.Line) (billIDs, openingIDs []string) {
	for _, l := range lines {
		if l.TargetKind == creditapplication.TargetOpening {
			openingIDs = append(openingIDs, l.TargetID)
		} else {
			billIDs = append(billIDs, l.TargetID)
		}
	}
	return billIDs, openingIDs
}

// check refuses the first line, in request order, that its target as it stands cannot take ([billRefusal],
// [openingRefusal]), and changes nothing: a writer under the supplier's money lock runs it before its first write.
// Every target's balance comes from one read ([TargetBalanceReader]), without the rows' locks: their money moves only
// under the lock the caller holds (R3), and [creditSettlement.apply] judges each again under its row lock. The caller
// has refused a target that is not there or another supplier's ([creditSettlement.refuseOtherTargets]); one missing
// here is refused as not found all the same.
func (s creditSettlement) check(ctx context.Context, tid tenant.ID, appliedOn time.Time, lines []creditapplication.Line) error {
	if len(lines) == 0 {
		return nil
	}
	billIDs, openingIDs := targetIDs(lines)
	bills, openings, err := s.balances.TargetBalances(ctx, tid, billIDs, openingIDs)
	if err != nil {
		return err
	}
	for i, l := range lines {
		if l.TargetKind == creditapplication.TargetOpening {
			o, ok := openings[l.TargetID]
			if !ok {
				return &settlement.LineError{Index: i, Field: "target_id", Err: fmt.Errorf("%w: %s", openingpayable.ErrNotFound, l.TargetID)}
			}
			err = openingRefusal(i, o, appliedOn, l.AmountPaise)
		} else {
			b, ok := bills[l.TargetID]
			if !ok {
				return &settlement.LineError{Index: i, Field: "target_id", Err: fmt.Errorf("%w: %s", bill.ErrNotFound, l.TargetID)}
			}
			err = billRefusal(i, b, appliedOn, l.AmountPaise)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// apply sets each line against its target, in the order the request names them, under the target's row lock: a bill
// counts it as debited when the credit comes from a debit note (fromDebitNote), else as paid; an opening payable
// counts it as paid. Every target is the party's: the caller refused the others before its money lock
// ([refuseOtherTargets]). A line its target cannot take is refused as [billRefusal] or [openingRefusal] says.
func (s creditSettlement) apply(ctx context.Context, tid tenant.ID, fromDebitNote bool, appliedOn time.Time, lines []creditapplication.Line, now time.Time) error {
	for i, l := range lines {
		var err error
		if l.TargetKind == creditapplication.TargetOpening {
			err = s.settleOpening(ctx, tid, appliedOn, i, l, now)
		} else {
			err = s.settleBill(ctx, tid, fromDebitNote, appliedOn, i, l, now)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// settleBill sets line i against its bill, the party's, under the bill's lock.
func (s creditSettlement) settleBill(ctx context.Context, tid tenant.ID, fromDebitNote bool, appliedOn time.Time, i int, l creditapplication.Line, now time.Time) error {
	err := s.bills.UpdateByID(ctx, tid, bill.ID(l.TargetID), func(b *bill.Bill) (bool, error) {
		if err := billRefusal(i, b.Balance(), appliedOn, l.AmountPaise); err != nil {
			return false, err
		}
		take := b.ApplyPayment
		if fromDebitNote {
			take = b.ApplyDebit
		}
		if err := take(l.AmountPaise, now); err != nil {
			return false, lineRefusal(i, err)
		}
		return true, nil
	})
	return missingTarget(i, err, bill.ErrNotFound)
}

// settleOpening sets line i against its opening payable, the party's, under the entry's lock.
func (s creditSettlement) settleOpening(ctx context.Context, tid tenant.ID, appliedOn time.Time, i int, l creditapplication.Line, now time.Time) error {
	err := s.openings.UpdateByID(ctx, tid, openingpayable.ID(l.TargetID), func(o *openingpayable.OpeningPayable) (bool, error) {
		if err := openingRefusal(i, o.Balance(), appliedOn, l.AmountPaise); err != nil {
			return false, err
		}
		if err := o.ApplyPayment(l.AmountPaise, now); err != nil {
			return false, lineRefusal(i, err)
		}
		return true, nil
	})
	return missingTarget(i, err, openingpayable.ErrNotFound)
}

// billRefusal is line i's refusal by a bill whose balance as it stands is b, or nil, the first met answering (one
// place for the rule: [creditSettlement.check] asks it of the balances read before the first write,
// [creditSettlement.apply] of each bill under its row lock):
//
//   - a bill held for review or owing nothing: target_id, [creditapplication.ErrTargetNotOpen] (a held bill answers
//     this, never bill.ErrNeedsReview: bill.ApplyDebit does not look at the review, so the hold is checked here for
//     every source);
//   - applied before the bill's date: target_id, [creditapplication.ErrAppliedBeforeDocument];
//   - more than it owes: amount_paise, [creditapplication.ErrExceedsOutstanding] wrapping bill.ErrExceedsOutstanding
//     ([bill.Balance.CheckTake]).
func billRefusal(i int, b bill.Balance, appliedOn time.Time, amount int64) error {
	if b.Review != bill.ReviewOK || b.Outstanding <= 0 {
		return &settlement.LineError{Index: i, Field: "target_id",
			Err: fmt.Errorf("%w: bill %s is %s with %d outstanding", creditapplication.ErrTargetNotOpen, b.ID, b.Review, b.Outstanding)}
	}
	if err := notBefore(i, appliedOn, b.BillDate); err != nil {
		return err
	}
	return lineRefusal(i, b.CheckTake(amount))
}

// openingRefusal is line i's refusal by an opening payable whose balance as it stands is o, or nil, the first met
// answering (as [billRefusal]):
//
//   - a credit (open_paise below zero; an on-account payment always is one, by its CHECK), which is a source and
//     never a target, or an entry that owes nothing: target_id, [creditapplication.ErrTargetNotOpen]
//     ([openingpayable.Balance.CheckPayment]);
//   - applied before its bill date: target_id, [creditapplication.ErrAppliedBeforeDocument];
//   - more than it owes: amount_paise, [creditapplication.ErrExceedsOutstanding] wrapping
//     openingpayable.ErrExceedsOutstanding.
func openingRefusal(i int, o openingpayable.Balance, appliedOn time.Time, amount int64) error {
	if o.IsCredit() {
		return &settlement.LineError{Index: i, Field: "target_id",
			Err: fmt.Errorf("%w: opening payable %s is a credit (%s, %d open)", creditapplication.ErrTargetNotOpen, o.ID, o.Kind, o.OpenPaise)}
	}
	refusal := o.CheckPayment(amount)
	if errors.Is(refusal, creditapplication.ErrTargetNotOpen) {
		return lineRefusal(i, refusal)
	}
	if err := notBefore(i, appliedOn, o.BillDate); err != nil {
		return err
	}
	return lineRefusal(i, refusal)
}

// notBefore refuses line i when it is applied before its target's document date.
func notBefore(i int, appliedOn, documentDate time.Time) error {
	if err := appliedNotBefore(appliedOn, documentDate); err != nil {
		return &settlement.LineError{Index: i, Field: "target_id", Err: err}
	}
	return nil
}

// appliedNotBefore is [creditapplication.ErrAppliedBeforeDocument] when the calendar date appliedOn falls before
// the document's date, else nil.
func appliedNotBefore(appliedOn, documentDate time.Time) error {
	if dateOf(appliedOn).Before(dateOf(documentDate)) {
		return fmt.Errorf("%w: applied on %s, the document is of %s", creditapplication.ErrAppliedBeforeDocument,
			appliedOn.Format(time.DateOnly), documentDate.Format(time.DateOnly))
	}
	return nil
}

// dateOf is t's wall-clock date at midnight UTC.
func dateOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// lineRefusal is the target's own refusal of line i in the apply-credit vocabulary: owing nothing on target_id,
// more than it owes on amount_paise (wrapping the target's sentinel too); anything else as it came.
func lineRefusal(i int, err error) error {
	switch {
	case errors.Is(err, creditapplication.ErrTargetNotOpen):
		return &settlement.LineError{Index: i, Field: "target_id", Err: err}
	case errors.Is(err, bill.ErrExceedsOutstanding), errors.Is(err, openingpayable.ErrExceedsOutstanding):
		return &settlement.LineError{Index: i, Field: "amount_paise", Err: fmt.Errorf("%w: %w", creditapplication.ErrExceedsOutstanding, err)}
	}
	return err
}

// missingTarget names line i's target_id when its target is not there (notFound); anything else as it came.
func missingTarget(i int, err, notFound error) error {
	if errors.Is(err, notFound) {
		return &settlement.LineError{Index: i, Field: "target_id", Err: err}
	}
	return err
}

// reverse puts each application's amount back on its target: a bill takes back a debit when the credit came from a
// debit note (bill.ReverseDebit names the note), else a payment; an opening payable takes back a payment. The targets
// never refuse an amount they were given ([bill.Bill.ReversePayment]), whatever was settled since; any error comes as
// it is. Every application's target is of the supplier whose money lock the caller holds (an application's target
// is always its party's). The sources' own restore and the reversals' insert are the caller's
// ([ReverseCreditApplicationHandler], [CancelPaymentHandler]).
func (s creditSettlement) reverse(ctx context.Context, tid tenant.ID, apps []*creditapplication.Application, now time.Time) error {
	for _, a := range apps {
		var err error
		if a.TargetKind() == creditapplication.TargetOpening {
			err = s.openings.UpdateByID(ctx, tid, openingpayable.ID(a.TargetID()), func(o *openingpayable.OpeningPayable) (bool, error) {
				return true, o.ReversePayment(a.AmountPaise(), now)
			})
		} else {
			err = s.bills.UpdateByID(ctx, tid, bill.ID(a.TargetID()), func(b *bill.Bill) (bool, error) {
				if a.SourceKind() == creditapplication.SourceDebitNote {
					return true, b.ReverseDebit(a.SourceID(), a.AmountPaise(), now)
				}
				return true, b.ReversePayment(a.AmountPaise(), now)
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}
