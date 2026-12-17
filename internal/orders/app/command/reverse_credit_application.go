package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// ReverseCreditApplicationCommand is the input of POST /credit-applications/{id}/reversals: undo one application of a
// customer's credit with a reversing entry. Its day is the company's business day (the terms reader's, F19).
type ReverseCreditApplicationCommand struct {
	TenantID tenant.ID
	// Author is who undoes it: a member, or LeadKart's operator person inside the company's operator scope.
	Author        creditapplication.Author
	ApplicationID creditapplication.ID
	// Reason is why (1 to creditapplication.MaxReasonChars characters once trimmed).
	Reason string
}

// ReverseCreditApplicationHandler undoes an application of customer credit in ONE tenant transaction under the
// customer's money lock (P, the lock rules R1-R5 of [MoneyLocker]), in plan 1's shape (F7): the application is read
// without a lock for its customer (an application's party never changes), P is taken, the application is read again
// under P (an undo that committed while this one waited is seen), a receipt source gets its money on account back under
// its row lock, and the reversal is written with its event (its insert recomputes the receivables it names: the target
// owes again, an opening or invoice source holds its credit again).
type ReverseCreditApplicationHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	apps     creditapplication.Repository
	receipts receipt.Repository
	clock    businessClock
	newID    func() creditapplication.ID
}

// NewReverseCreditApplicationHandler wires the handler; terms gives the business day, now and newID are required.
func NewReverseCreditApplicationHandler(uow pg.UnitOfWork, money MoneyLocker, apps creditapplication.Repository, receipts receipt.Repository,
	terms InvoiceTermsReader, now func() time.Time, newID func() creditapplication.ID) ReverseCreditApplicationHandler {
	if uow == nil || money == nil || apps == nil || receipts == nil || newID == nil {
		panic("command: NewReverseCreditApplicationHandler needs the unit of work, the money lock, the applications, the receipts and newID")
	}
	return ReverseCreditApplicationHandler{uow: uow, money: money, apps: apps, receipts: receipts, clock: newBusinessClock(terms, now), newID: newID}
}

// Handle undoes the application and names its source. Refusals (a refusal writes nothing): creditapplication.ErrNotFound
// (no such application, before any lock), ErrNotReversible (it is a reversal), ErrAlreadyReversed (it has its reversal,
// also one that committed while this write waited for P: the unique key on reverses_id is the backstop), ErrInvalid
// (the reason, the author).
func (h ReverseCreditApplicationHandler) Handle(ctx context.Context, cmd ReverseCreditApplicationCommand) (SourceRef, error) {
	if cmd.TenantID == "" {
		return SourceRef{}, errors.New("orders reverse_credit_application: tenant id required")
	}
	today, err := h.clock.today(ctx, cmd.TenantID)
	if err != nil {
		return SourceRef{}, fmt.Errorf("orders reverse_credit_application: %w", err)
	}
	now := h.clock.now().UTC()
	var source SourceRef
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		seen, err := h.apps.GetByID(ctx, cmd.TenantID, cmd.ApplicationID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.PartyID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		of, err := h.apps.GetByID(ctx, cmd.TenantID, cmd.ApplicationID)
		if err != nil {
			return err
		}
		reversal, err := creditapplication.NewReversal(of, cmd.Reason, cmd.Author, today, now, h.newID())
		if err != nil {
			return err
		}
		source = SourceRef{Kind: of.SourceKind(), ID: of.SourceID()}
		if of.SourceKind() == creditapplication.SourceReceipt {
			if err := h.receipts.UpdateByID(ctx, cmd.TenantID, receipt.ID(of.SourceID()), func(r *receipt.Receipt) (bool, error) {
				return true, r.RestoreCredit(of.AmountPaise(), now)
			}); err != nil {
				return fmt.Errorf("give the receipt its money back: %w", err)
			}
		}
		return h.apps.Add(ctx, reversal)
	})
	if err != nil {
		return SourceRef{}, err
	}
	return source, nil
}
