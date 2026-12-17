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

// ReverseCreditApplicationHandler undoes a credit application in ONE tenant transaction under the money lock of the
// application's supplier ([creditSettlement]): the application is read again under that lock, then the source is
// locked and gets its credit back, the target is locked and owes the amount again, and the reversal is written with
// its event.
type ReverseCreditApplicationHandler struct {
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

// NewReverseCreditApplicationHandler wires the handler; now and newID are required.
func NewReverseCreditApplicationHandler(uow pg.TenantUnitOfWork, money MoneyLocker, apps creditapplication.Repository, payments payment.Repository, bills bill.Repository, openings openingpayable.Repository, notes debitnote.Repository, now func() time.Time, newID func() creditapplication.ID) ReverseCreditApplicationHandler {
	if now == nil || newID == nil {
		panic("command: NewReverseCreditApplicationHandler now and newID are required")
	}
	return ReverseCreditApplicationHandler{uow: uow, money: money, apps: apps, payments: payments, openings: openings, notes: notes,
		settle: creditSettlement{bills: bills, openings: openings}, now: now, newID: newID}
}

// Handle undoes the application and answers its source. Refusals: creditapplication.ErrNotFound (no such
// application), ErrNotReversible (it is a reversal), ErrAlreadyReversed (it has its reversal, also when one
// committed while this write waited for the supplier's money lock), ErrInvalid (the reason, the author, no business
// day). A refusal writes nothing.
func (h ReverseCreditApplicationHandler) Handle(ctx context.Context, cmd ReverseCreditApplicationCommand) (SourceRef, error) {
	if err := requireTenant("reverse credit application", cmd.TenantID); err != nil {
		return SourceRef{}, err
	}
	appliedOn, err := applicationDate(time.Time{}, cmd.Today)
	if err != nil {
		return SourceRef{}, err
	}
	now := h.now()
	var source SourceRef
	err = h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		// read once to learn whose money lock to take (an application's party never changes); what is reversed is the
		// read under that lock, so an undo that committed while this one waited is seen
		seen, err := h.apps.GetByID(ctx, cmd.TenantID, cmd.ApplicationID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.PartyID()); err != nil {
			return err
		}
		of, err := h.apps.GetByID(ctx, cmd.TenantID, cmd.ApplicationID)
		if err != nil {
			return err
		}
		reversal, err := creditapplication.NewReversal(of, cmd.Reason, cmd.Author, appliedOn, now, h.newID())
		if err != nil {
			return err
		}
		source = SourceRef{Kind: of.SourceKind(), ID: of.SourceID()}
		if err := h.restoreSource(ctx, cmd.TenantID, source, of.AmountPaise(), now); err != nil {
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

// restoreSource locks the source and gives it back amount.
func (h ReverseCreditApplicationHandler) restoreSource(ctx context.Context, tid tenant.ID, src SourceRef, amount int64, now time.Time) error {
	switch src.Kind {
	case creditapplication.SourcePayment:
		return h.payments.UpdateByID(ctx, tid, payment.ID(src.ID), func(p *payment.Payment) (bool, error) {
			return true, p.RestoreCredit(amount, now)
		})
	case creditapplication.SourceOpening:
		return h.openings.UpdateByID(ctx, tid, openingpayable.ID(src.ID), func(o *openingpayable.OpeningPayable) (bool, error) {
			return true, o.RestoreCredit(amount, now)
		})
	case creditapplication.SourceDebitNote:
		return h.notes.UpdateByID(ctx, tid, debitnote.ID(src.ID), func(d *debitnote.DebitNote) (bool, error) {
			return true, d.RestoreCredit(amount, now)
		})
	}
	return fmt.Errorf("%w: source_kind %q", creditapplication.ErrInvalid, src.Kind)
}
