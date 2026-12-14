package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// creditSettlement moves the targets of a write that sets a supplier's credit against what the company owes it (the
// apply-credit spec 2026-12-14), or undoes such a setting: each bill and opening payable a line or an application
// names, under that row's lock, in the one settlement order. The source's own move (its UseCredit or RestoreCredit
// under its lock) and the entries' insert are the caller's ([ApplyCreditHandler], [RecordPaymentHandler],
// [ReverseCreditApplicationHandler], [CancelPaymentHandler]); all of it runs in the caller's one tenant transaction,
// so a refusal rolls every move back.
//
// # Lock order
//
// Every purchase write that settles credit, or undoes it, takes its row locks in one canonical order; this file
// owns it:
//
//  1. The source first: the payment, opening payable or debit note that holds the credit, locked by its
//     UpdateByID ([ApplyCreditHandler], [ReverseCreditApplicationHandler], [CancelPaymentHandler]). A payment
//     entered with its applications is a new row and locks no source.
//  2. Then the targets, sorted bill before opening payable, each kind by target id bytewise ([settlementOrder]),
//     each locked by its UpdateByID ([creditSettlement.apply], [creditSettlement.reverse]).
//
// A writer may take step 2 inside step 1's mutator ([CancelPaymentHandler] reverses the targets there, so the payment
// is written once and its own fact reaches the outbox last); the source's lock is held either way, so the order stands.
//
// A reversal reads its application again once the source is locked, so two undoings of one application (two
// reversals, or a reversal and the cancellation of its payment) queue on the source and the second finds it
// reversed; the unique key on reverses_id is the backstop.
//
// A bulk caller that settles many of one party's documents in one transaction (the import's "apply oldest first
// for every party", plan 3) locks the party's credit openings in id order, then its bill openings in id order.
//
// Why this cannot deadlock: a document is a source only while it holds credit (money on account, an opening
// below zero, an issued debit note with no bill) and a target only while it owes (outstanding above zero). A write
// never moves a row across that line (a source gives credit up to zero, a target takes payment down to zero, and
// a reversal moves each back on its own side), so every row is in the same class for every writer. Every writer
// takes its credit rows before any owing row, and the rows of each class in the same total order; two writers
// therefore always queue for shared rows in the same order, and no cycle of waits can form.
type creditSettlement struct {
	bills    bill.Repository
	openings openingpayable.Repository
}

// apply sets each line against its target, locked in [settlementOrder]: a bill counts it as debited when the credit
// comes from a debit note (fromDebitNote), else as paid; an opening payable counts it as paid. A line is refused
// with a [*settlement.LineError] carrying the line's index in the request (not in the lock order):
//
//   - a target of another supplier: target_id, [creditapplication.ErrNotSameParty];
//   - a bill held for review or owing nothing, an opening payable that owes nothing: target_id,
//     [creditapplication.ErrTargetNotOpen] (a held bill answers this here, never bill.ErrNeedsReview);
//   - applied before the target's bill date: target_id, [creditapplication.ErrAppliedBeforeDocument];
//   - a target that is not there: target_id, bill.ErrNotFound or openingpayable.ErrNotFound;
//   - more than the target owes: amount_paise, [creditapplication.ErrExceedsOutstanding] wrapping the target's own
//     refusal (bill.ErrExceedsOutstanding, openingpayable.ErrExceedsOutstanding).
func (s creditSettlement) apply(ctx context.Context, tid tenant.ID, partyID string, fromDebitNote bool, appliedOn time.Time, lines []creditapplication.Line, now time.Time) error {
	for _, i := range settlementOrder(lines) {
		var err error
		if lines[i].TargetKind == creditapplication.TargetOpening {
			err = s.settleOpening(ctx, tid, partyID, appliedOn, i, lines[i], now)
		} else {
			err = s.settleBill(ctx, tid, partyID, fromDebitNote, appliedOn, i, lines[i], now)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// settleBill sets line i against its bill under the bill's lock.
func (s creditSettlement) settleBill(ctx context.Context, tid tenant.ID, partyID string, fromDebitNote bool, appliedOn time.Time, i int, l creditapplication.Line, now time.Time) error {
	err := s.bills.UpdateByID(ctx, tid, bill.ID(l.TargetID), func(b *bill.Bill) (bool, error) {
		if err := sameParty(i, partyID, b.SupplierID()); err != nil {
			return false, err
		}
		// bill.ApplyDebit does not look at the review, so the hold is checked here for every source
		if b.Review() != bill.ReviewOK || b.Outstanding() <= 0 {
			return false, &settlement.LineError{Index: i, Field: "target_id",
				Err: fmt.Errorf("%w: bill %s is %s with %d outstanding", creditapplication.ErrTargetNotOpen, b.ID(), b.Review(), b.Outstanding())}
		}
		if err := notBefore(i, appliedOn, b.BillDate()); err != nil {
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

// settleOpening sets line i against its opening payable under the entry's lock; the entry itself refuses one that
// owes nothing.
func (s creditSettlement) settleOpening(ctx context.Context, tid tenant.ID, partyID string, appliedOn time.Time, i int, l creditapplication.Line, now time.Time) error {
	err := s.openings.UpdateByID(ctx, tid, openingpayable.ID(l.TargetID), func(o *openingpayable.OpeningPayable) (bool, error) {
		if err := sameParty(i, partyID, o.SupplierID()); err != nil {
			return false, err
		}
		if err := notBefore(i, appliedOn, o.BillDate()); err != nil {
			return false, err
		}
		if err := o.ApplyPayment(l.AmountPaise, now); err != nil {
			return false, lineRefusal(i, err)
		}
		return true, nil
	})
	return missingTarget(i, err, openingpayable.ErrNotFound)
}

// settlementOrder is the indexes of lines in the lock order: the bills before the opening payables, each kind by
// target id bytewise.
func settlementOrder(lines []creditapplication.Line) []int {
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(targetRank(lines[a].TargetKind), targetRank(lines[b].TargetKind)), compareStrings(lines[a].TargetID, lines[b].TargetID))
	})
	return order
}

// targetRank puts the bills before the opening payables in the lock order.
func targetRank(k creditapplication.TargetKind) int {
	if k == creditapplication.TargetOpening {
		return 1
	}
	return 0
}

// sameParty refuses line i when its target belongs to a supplier other than the party.
func sameParty(i int, partyID, supplierID string) error {
	if supplierID != partyID {
		return &settlement.LineError{Index: i, Field: "target_id", Err: fmt.Errorf("%w: the target is of supplier %s", creditapplication.ErrNotSameParty, supplierID)}
	}
	return nil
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

// reverse puts each application's amount back on its target, locked in [settlementOrder]: a bill takes back a debit
// when the credit came from a debit note (bill.ReverseDebit names the note), else a payment; an opening payable
// takes back a payment. The targets never refuse an amount they were given ([bill.Bill.ReversePayment]), whatever
// was settled since; any error comes as it is. The sources' own restore and the reversals' insert are the caller's
// ([ReverseCreditApplicationHandler], [CancelPaymentHandler]).
func (s creditSettlement) reverse(ctx context.Context, tid tenant.ID, apps []*creditapplication.Application, now time.Time) error {
	lines := make([]creditapplication.Line, len(apps))
	for i, a := range apps {
		lines[i] = creditapplication.Line{TargetKind: a.TargetKind(), TargetID: a.TargetID(), AmountPaise: a.AmountPaise()}
	}
	for _, i := range settlementOrder(lines) {
		a := apps[i]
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
