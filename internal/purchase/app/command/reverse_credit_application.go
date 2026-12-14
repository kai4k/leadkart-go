package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// ReverseCreditApplicationCommand is the input of POST /purchase/credit-applications/{id}/reversals: undo one
// application with a reversing entry.
type ReverseCreditApplicationCommand struct {
	TenantID tenant.ID
	// Author is who undoes it: a member, or LeadKart's operator person inside the company's operator scope.
	Author        creditapplication.Author
	ApplicationID creditapplication.ID
	// Reason is why (1 to creditapplication.MaxReasonChars characters once trimmed).
	Reason string
	// Today is the company's business day (the port's business clock): the reversal's applied_on.
	Today time.Time
}

// SourceRef names the document that held an application's credit: the port answers its GET (ADR 0074).
type SourceRef struct {
	Kind creditapplication.SourceKind
	ID   string
}

// ReverseCreditApplicationHandler undoes a credit application in ONE tenant transaction, in the one lock order
// ([creditSettlement]): the source is locked and the application read again under that lock, then the source gets
// its credit back, the target is locked and owes the amount again, and the reversal is written with its event.
type ReverseCreditApplicationHandler struct {
	uow      pg.TenantUnitOfWork
	apps     creditapplication.Repository
	payments payment.Repository
	openings openingpayable.Repository
	notes    debitnote.Repository
	settle   creditSettlement
	now      func() time.Time
	newID    func() creditapplication.ID
}

// NewReverseCreditApplicationHandler wires the handler; now and newID are required.
func NewReverseCreditApplicationHandler(uow pg.TenantUnitOfWork, apps creditapplication.Repository, payments payment.Repository, bills bill.Repository, openings openingpayable.Repository, notes debitnote.Repository, now func() time.Time, newID func() creditapplication.ID) ReverseCreditApplicationHandler {
	if now == nil || newID == nil {
		panic("command: NewReverseCreditApplicationHandler now and newID are required")
	}
	return ReverseCreditApplicationHandler{uow: uow, apps: apps, payments: payments, openings: openings, notes: notes,
		settle: creditSettlement{bills: bills, openings: openings}, now: now, newID: newID}
}

// Handle undoes the application and answers its source. Refusals: creditapplication.ErrNotFound (no such
// application), ErrNotReversible (it is a reversal), ErrAlreadyReversed (it has its reversal, also when one
// committed while this write waited for the source's lock), ErrInvalid (the reason, the author, no business day).
// A refusal writes nothing.
func (h ReverseCreditApplicationHandler) Handle(ctx context.Context, cmd ReverseCreditApplicationCommand) (SourceRef, error) {
	if err := requireTenant("reverse credit application", cmd.TenantID); err != nil {
		return SourceRef{}, err
	}
	if _, err := applicationDate(time.Time{}, cmd.Today); err != nil {
		return SourceRef{}, err
	}
	now := h.now()
	var source SourceRef
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		// read once to learn which source to lock; what is reversed is the read under that lock
		seen, err := h.apps.GetByID(ctx, cmd.TenantID, cmd.ApplicationID)
		if err != nil {
			return err
		}
		source = SourceRef{Kind: seen.SourceKind(), ID: seen.SourceID()}
		var of *creditapplication.Application
		var reversal *creditapplication.Batch
		err = h.restoreSource(ctx, cmd.TenantID, source, now, func() (int64, error) {
			fresh, gerr := h.apps.GetByID(ctx, cmd.TenantID, cmd.ApplicationID)
			if gerr != nil {
				return 0, gerr
			}
			r, rerr := creditapplication.NewReversal(fresh, cmd.Reason, cmd.Author, onBusinessDay(now, cmd.Today), h.newID())
			if rerr != nil {
				return 0, rerr
			}
			of, reversal = fresh, r
			return fresh.AmountPaise(), nil
		})
		if err != nil {
			return err
		}
		if err := h.settle.reverse(ctx, cmd.TenantID, []*creditapplication.Application{of}, now); err != nil {
			return err
		}
		return h.apps.Add(ctx, reversal)
	})
	if err != nil {
		return SourceRef{}, err
	}
	return source, nil
}

// restoreSource locks the source and gives it back the amount undo answers; undo runs under the lock.
func (h ReverseCreditApplicationHandler) restoreSource(ctx context.Context, tid tenant.ID, src SourceRef, now time.Time, undo func() (int64, error)) error {
	switch src.Kind {
	case creditapplication.SourcePayment:
		return h.payments.UpdateByID(ctx, tid, payment.ID(src.ID), func(p *payment.Payment) (bool, error) {
			return giveBack(undo, func(amount int64) error { return p.RestoreCredit(amount, now) })
		})
	case creditapplication.SourceOpening:
		return h.openings.UpdateByID(ctx, tid, openingpayable.ID(src.ID), func(o *openingpayable.OpeningPayable) (bool, error) {
			return giveBack(undo, func(amount int64) error { return o.RestoreCredit(amount, now) })
		})
	case creditapplication.SourceDebitNote:
		return h.notes.UpdateByID(ctx, tid, debitnote.ID(src.ID), func(d *debitnote.DebitNote) (bool, error) {
			return giveBack(undo, func(amount int64) error { return d.RestoreCredit(amount, now) })
		})
	}
	return fmt.Errorf("%w: source_kind %q", creditapplication.ErrInvalid, src.Kind)
}

// giveBack is a source's mutator in a reversal: what undo answers, then the restore of that amount.
func giveBack(undo func() (int64, error), restore func(amount int64) error) (bool, error) {
	amount, err := undo()
	if err != nil {
		return false, err
	}
	if err := restore(amount); err != nil {
		return false, err
	}
	return true, nil
}

// onBusinessDay is the instant now seen on the company's business day today: its wall-clock date is today and its
// instant is now. It is the business clock creditapplication.NewReversal reads (applied_on is the date, created_at
// the instant).
func onBusinessDay(now, today time.Time) time.Time {
	shift := dateOf(today).Sub(dateOf(now.UTC()))
	return now.In(time.FixedZone("business day", int(shift/time.Second)))
}
