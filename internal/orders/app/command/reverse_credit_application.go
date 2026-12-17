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
	balances creditapplication.BalanceReader
	receipts receipt.Repository
	clock    businessClock
	newID    func() creditapplication.ID
}

// NewReverseCreditApplicationHandler wires the handler; balances answers whether an invoice the application names is
// frozen by its order's pending settlement, terms gives the business day, now and newID are required.
func NewReverseCreditApplicationHandler(uow pg.UnitOfWork, money MoneyLocker, apps creditapplication.Repository, balances creditapplication.BalanceReader,
	receipts receipt.Repository, terms InvoiceTermsReader, now func() time.Time, newID func() creditapplication.ID) ReverseCreditApplicationHandler {
	if uow == nil || money == nil || apps == nil || balances == nil || receipts == nil || newID == nil {
		panic("command: NewReverseCreditApplicationHandler needs the unit of work, the money lock, the applications, the balances, the receipts and newID")
	}
	return ReverseCreditApplicationHandler{uow: uow, money: money, apps: apps, balances: balances, receipts: receipts,
		clock: newBusinessClock(terms, now), newID: newID}
}

// Handle undoes the application and names its source. Refusals (a refusal writes nothing): creditapplication.ErrNotFound
// (no such application, before any lock), ErrNotReversible (it is a reversal), ErrAlreadyReversed (it has its reversal,
// also one that committed while this write waited for P: the unique key on reverses_id is the backstop), ErrInvalid
// (the reason, the author), then, under P, ErrOrderSettling (an invoice it is in or out of belongs to an order whose
// cancel is not settled yet, re-review N2).
func (h ReverseCreditApplicationHandler) Handle(ctx context.Context, cmd ReverseCreditApplicationCommand) (SourceRef, error) {
	if cmd.TenantID == "" {
		return SourceRef{}, errors.New("orders reverse_credit_application: tenant id required")
	}
	today, offset, err := h.clock.businessDay(ctx, cmd.TenantID)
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
		if err := checkNotSettling(ctx, h.balances, cmd.TenantID, offset, []*creditapplication.Application{of}); err != nil {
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

// checkNotSettling refuses (creditapplication.ErrOrderSettling, re-review N2) the reversal of apps when an invoice one
// of them is in or out of belongs to an order whose cancel is not settled yet: read under the customer's money lock the
// caller holds, which the settlement takes too. No invoice named reads nothing.
func checkNotSettling(ctx context.Context, balances creditapplication.BalanceReader, tid tenant.ID, offset int, apps []*creditapplication.Application) error {
	var refs []creditapplication.DocRef
	for _, a := range apps {
		if a.SourceKind() == creditapplication.SourceInvoice {
			refs = append(refs, creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: a.SourceID()})
		}
		if a.TargetKind() == creditapplication.TargetInvoice {
			refs = append(refs, creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: a.TargetID()})
		}
	}
	if len(refs) == 0 {
		return nil
	}
	got, err := balances.Balances(ctx, tid, offset, refs)
	if err != nil {
		return fmt.Errorf("read the invoices' state: %w", err)
	}
	return creditapplication.CheckNotSettling(got, refs)
}
