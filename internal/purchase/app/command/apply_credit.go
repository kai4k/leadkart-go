package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// ApplyCreditCommand is the input of POST /purchase/credit-applications: set credit a supplier's source holds
// against the supplier's bills and opening bills.
type ApplyCreditCommand struct {
	TenantID tenant.ID
	// Author is who applies it: a member, or LeadKart's operator person inside the company's operator scope.
	Author creditapplication.Author
	// PartyID is the supplier both the source and every target belong to.
	PartyID    string
	SourceKind creditapplication.SourceKind
	SourceID   string
	// AppliedOn is the accounting date of the applications; zero is Today. Never after Today, never before the
	// source's or a target's document date.
	AppliedOn time.Time
	// Today is the company's business day (the port's business clock).
	Today time.Time
	Lines []creditapplication.Line
}

// ApplyCreditHandler applies a supplier's credit (a payment's money on account, an opening credit or an issued
// debit note with no bill) to the supplier's bills and opening bills, in ONE tenant transaction under the supplier's
// money lock ([creditSettlement]): the source and every target are first refused from an unlocked read if they are
// not there or another supplier's; then, under the lock, the source gives up the lines' sum under its row lock, each
// target is settled under its row lock in the order the request names them, and the applications are written with
// their event. Two writes of one supplier queue on its money lock, so a credit never goes below zero.
type ApplyCreditHandler struct {
	uow      pg.TenantUnitOfWork
	money    MoneyLocker
	apps     creditapplication.Repository
	payments payment.Repository
	openings openingpayable.Repository
	notes    debitnote.Repository
	settle   creditSettlement
	now      func() time.Time
	newID    func() creditapplication.ID
}

// NewApplyCreditHandler wires the handler; now and newID are required.
func NewApplyCreditHandler(uow pg.TenantUnitOfWork, money MoneyLocker, parties TargetPartyReader, apps creditapplication.Repository, payments payment.Repository, bills bill.Repository, openings openingpayable.Repository, notes debitnote.Repository, now func() time.Time, newID func() creditapplication.ID) ApplyCreditHandler {
	if parties == nil {
		panic("command: NewApplyCreditHandler parties is required")
	}
	if now == nil || newID == nil {
		panic("command: NewApplyCreditHandler now and newID are required")
	}
	return ApplyCreditHandler{uow: uow, money: money, apps: apps, payments: payments, openings: openings, notes: notes,
		settle: creditSettlement{bills: bills, openings: openings, parties: parties}, now: now, newID: newID}
}

// Handle applies the credit. Refusals, the first met answering (one contract with the customer's credit in orders; a
// refusal writes nothing):
//
//  1. decided by the command alone: creditapplication.ErrInvalid (applied after Today, an unknown source kind, the
//     lines' shape);
//  2. immutable facts, from an unlocked read before the supplier's money lock (R2 in [creditSettlement]): the source
//     not there (payment.ErrNotFound, openingpayable.ErrNotFound, debitnote.ErrNotFound), then another supplier's
//     (creditapplication.ErrNotSameParty); then each target in request order, not there, then another supplier's
//     (a *settlement.LineError on target_id, [creditSettlement.refuseOtherTargets]);
//  3. under the lock, the source's state: applied before its date (ErrAppliedBeforeDocument), ErrSourceNotCredit,
//     ErrExceedsCredit on the lines' sum;
//  4. each line in request order under its target's row lock: target_not_open, applied_before_document,
//     exceeds_outstanding (a *settlement.LineError, [billRefusal], [openingRefusal]).
func (h ApplyCreditHandler) Handle(ctx context.Context, cmd ApplyCreditCommand) error {
	if err := requireTenant("apply credit", cmd.TenantID); err != nil {
		return err
	}
	appliedOn, err := applicationDate(cmd.AppliedOn, cmd.Today)
	if err != nil {
		return err
	}
	now := h.now()
	batch, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: cmd.PartyID, SourceKind: cmd.SourceKind,
		SourceID: cmd.SourceID, AppliedOn: appliedOn, Lines: cmd.Lines, Author: cmd.Author, Now: now, NewID: h.newID})
	if err != nil {
		return err
	}
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		if err := h.sourceOfParty(ctx, cmd); err != nil {
			return err
		}
		if err := h.settle.refuseOtherTargets(ctx, cmd.TenantID, cmd.PartyID, cmd.Lines); err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.PartyID); err != nil {
			return err
		}
		return h.writeLocked(ctx, cmd, appliedOn, batch, now)
	})
}

// applicationDate is the accounting date of a write: appliedOn, or today when zero; after today is
// creditapplication.ErrInvalid (the port answers date_in_future before this; this is the handler's own guard).
func applicationDate(appliedOn, today time.Time) (time.Time, error) {
	day, err := businessDate(today, creditapplication.ErrInvalid)
	if err != nil {
		return time.Time{}, err
	}
	if appliedOn.IsZero() {
		return day, nil
	}
	if fieldcheck.CalendarDate(appliedOn).After(day) {
		return time.Time{}, fmt.Errorf("%w: applied_on %s is after the business day %s", creditapplication.ErrInvalid,
			appliedOn.Format(time.DateOnly), today.Format(time.DateOnly))
	}
	return fieldcheck.CalendarDate(appliedOn), nil
}

// businessDate is the calendar date of the business day today; a zero day is refused with the writer's invalid
// sentinel.
func businessDate(today time.Time, invalid error) (time.Time, error) {
	if today.IsZero() {
		return time.Time{}, fmt.Errorf("%w: the business day is required", invalid)
	}
	return fieldcheck.CalendarDate(today), nil
}

// sourceOfParty refuses, from an unlocked read before the supplier's money lock, a source that is not there or is of
// another supplier (R2 in [creditSettlement]: a row's supplier never changes and a row is never deleted, so the
// refusal stands under the lock). [ApplyCreditHandler.useSource] reads it again under its row lock for what it holds.
func (h ApplyCreditHandler) sourceOfParty(ctx context.Context, cmd ApplyCreditCommand) error {
	var supplierID string
	switch cmd.SourceKind {
	case creditapplication.SourcePayment:
		seen, err := h.payments.GetByID(ctx, cmd.TenantID, payment.ID(cmd.SourceID))
		if err != nil {
			return err
		}
		supplierID = seen.SupplierID()
	case creditapplication.SourceOpening:
		seen, err := h.openings.GetByID(ctx, cmd.TenantID, openingpayable.ID(cmd.SourceID))
		if err != nil {
			return err
		}
		supplierID = seen.SupplierID()
	case creditapplication.SourceDebitNote:
		seen, err := h.notes.GetByID(ctx, cmd.TenantID, debitnote.ID(cmd.SourceID))
		if err != nil {
			return err
		}
		supplierID = seen.SupplierID()
	default:
		return fmt.Errorf("%w: source_kind %q", creditapplication.ErrInvalid, cmd.SourceKind)
	}
	if supplierID != cmd.PartyID {
		// the text names no supplier: the person may not be allowed to know of the other one
		return fmt.Errorf("%w: the source belongs to another supplier", creditapplication.ErrNotSameParty)
	}
	return nil
}

// useSource takes amount off the source's credit under its row lock, the source the party's ([sourceOfParty]): not
// applied before its own date, then the source's own refusal (source_not_credit, exceeds_credit).
func (h ApplyCreditHandler) useSource(ctx context.Context, cmd ApplyCreditCommand, appliedOn time.Time, amount int64, now time.Time) error {
	switch cmd.SourceKind {
	case creditapplication.SourcePayment:
		return h.payments.UpdateByID(ctx, cmd.TenantID, payment.ID(cmd.SourceID), func(p *payment.Payment) (bool, error) {
			return moveSource(appliedOn, p.PaidOn(), func() error { return p.UseCredit(amount, now) })
		})
	case creditapplication.SourceOpening:
		return h.openings.UpdateByID(ctx, cmd.TenantID, openingpayable.ID(cmd.SourceID), func(o *openingpayable.OpeningPayable) (bool, error) {
			return moveSource(appliedOn, o.BillDate(), func() error { return o.UseCredit(amount, now) })
		})
	case creditapplication.SourceDebitNote:
		return h.notes.UpdateByID(ctx, cmd.TenantID, debitnote.ID(cmd.SourceID), func(d *debitnote.DebitNote) (bool, error) {
			return moveSource(appliedOn, company.BusinessDay(d.CreatedAt()), func() error { return d.UseCredit(amount, now) })
		})
	}
	return fmt.Errorf("%w: source_kind %q", creditapplication.ErrInvalid, cmd.SourceKind)
}

// moveSource is a source's mutator: the document date, then the move itself (use).
func moveSource(appliedOn, documentDate time.Time, use func() error) (bool, error) {
	if err := appliedNotBefore(appliedOn, documentDate); err != nil {
		return false, err
	}
	if err := use(); err != nil {
		return false, err
	}
	return true, nil
}

// writeLocked is the write of one batch, run in a transaction that already holds the supplier's money lock (P): the
// source gives up the lines' sum under its row lock, each target is settled under its row lock in request order, and
// the batch is added with its event. The apply of one source and the apply of an import's credits (one batch per
// credit, in one supplier's transaction) write through this one path.
func (h ApplyCreditHandler) writeLocked(ctx context.Context, cmd ApplyCreditCommand, appliedOn time.Time, batch *creditapplication.Batch,
	now time.Time) error {
	if err := h.useSource(ctx, cmd, appliedOn, batch.TotalPaise(), now); err != nil {
		return err
	}
	if err := h.settle.apply(ctx, cmd.TenantID, cmd.SourceKind == creditapplication.SourceDebitNote, appliedOn, cmd.Lines, now); err != nil {
		return err
	}
	return h.apps.Add(ctx, batch)
}
