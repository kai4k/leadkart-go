package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// SourceRef names the document whose credit a write applied (or gave back): the port answers that source's GET.
type SourceRef struct {
	Kind creditapplication.SourceKind
	ID   string
}

// ApplyCreditCommand is the input of POST /credit-applications: set credit one customer's source holds against the
// customer's open bills.
type ApplyCreditCommand struct {
	TenantID tenant.ID
	// Author is who applies it: a member, or LeadKart's operator person inside the company's operator scope.
	Author creditapplication.Author
	// PartyID is the customer lead both the source and every target belong to.
	PartyID    string
	SourceKind creditapplication.SourceKind
	SourceID   string
	// AppliedOn is the accounting date of the applications; zero is the company's business day. Never after the
	// business day ([ErrFutureDate]), never before the source's or a target's document date.
	AppliedOn time.Time
	Lines     []creditapplication.Line
}

// ApplyCreditHandler applies a customer's credit (a receipt's money on account, an opening credit or an overpaid
// invoice) to the customer's invoices and opening bills, in ONE tenant transaction under the customer's money lock (P,
// the lock rules R1-R5 of [MoneyLocker]): the documents are read under P, the lines checked against them
// ([creditapplication.CheckLines]), a receipt gives up the lines' sum under its row lock, and the applications are
// written with their event (their insert recomputes every invoice and opening they name). Two writes of one customer
// queue on P, so a credit never goes below zero.
type ApplyCreditHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	receipts receipt.Repository
	apps     creditapplication.Repository
	balances creditapplication.BalanceReader
	clock    businessClock
	newID    func() creditapplication.ID
}

// NewApplyCreditHandler wires the handler; terms gives the business day, now and newID are required.
func NewApplyCreditHandler(uow pg.UnitOfWork, money MoneyLocker, receipts receipt.Repository, apps creditapplication.Repository,
	balances creditapplication.BalanceReader, terms InvoiceTermsReader, now func() time.Time, newID func() creditapplication.ID) ApplyCreditHandler {
	if uow == nil || money == nil || receipts == nil || apps == nil || balances == nil || newID == nil {
		panic("command: NewApplyCreditHandler needs the unit of work, the money lock, the receipts, the applications, the balances and newID")
	}
	return ApplyCreditHandler{uow: uow, money: money, receipts: receipts, apps: apps, balances: balances, clock: newBusinessClock(terms, now), newID: newID}
}

// Handle applies the credit and names its source. Refusals, the first met answering (a refusal writes nothing):
//
//  1. [ErrFutureDate]: applied after the business day; creditapplication.ErrInvalid: the batch's shape (no lines,
//     no author, a line of the wrong shape);
//  2. from an unlocked read of immutable facts, before P: the source is not there (creditapplication.ErrNotFound,
//     a receipt, an opening or an invoice alike) or is another customer's
//     (creditapplication.ErrNotSameParty); a target is not there or another customer's (a *settlement.LineError on
//     target_id);
//  3. under P, [creditapplication.CheckLines] against the documents as they stand, the source's refusals first
//     (applied before the source's date; source_not_credit: a receipt cancelled, pending or held for an order, an
//     opening or invoice not below zero; exceeds_credit on the lines' sum), then each line in request order
//     (target_not_open, applied_before_document, exceeds_outstanding). This is purchase's order, but for the
//     targets' customers, which this module refuses before P from the unlocked read.
func (h ApplyCreditHandler) Handle(ctx context.Context, cmd ApplyCreditCommand) (SourceRef, error) {
	if cmd.TenantID == "" {
		return SourceRef{}, errors.New("orders apply_credit: tenant id required")
	}
	// the policy, once: the business day the date is judged on, and the offset the documents are dated by
	today, offset, err := h.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return SourceRef{}, fmt.Errorf("orders apply_credit: %w", err)
	}
	appliedOn, err := notAfter(today, fieldcheck.CalendarDate(cmd.AppliedOn))
	if err != nil {
		return SourceRef{}, fmt.Errorf("orders apply_credit: %w", err)
	}
	now := h.clock.now().UTC()
	batch, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: cmd.PartyID, SourceKind: cmd.SourceKind,
		SourceID: cmd.SourceID, AppliedOn: appliedOn, Lines: cmd.Lines, Author: cmd.Author, Now: now, NewID: h.newID})
	if err != nil {
		return SourceRef{}, err
	}
	refs := creditRefs(cmd)
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.refuseOtherParties(ctx, cmd, offset, refs); err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.PartyID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return h.writeLocked(ctx, cmd, offset, appliedOn, batch, now)
	})
	if err != nil {
		return SourceRef{}, err
	}
	return SourceRef{Kind: cmd.SourceKind, ID: cmd.SourceID}, nil
}

// refuseOtherParties refuses, from an unlocked read of facts that never change (a receipt's customer, a document's
// customer and that it exists), a source or a target that is not there or is another customer's, before P is taken
// (one balances read for every document, the receipt by its key).
func (h ApplyCreditHandler) refuseOtherParties(ctx context.Context, cmd ApplyCreditCommand, offset int, refs []creditapplication.DocRef) error {
	seen, err := h.balances.Balances(ctx, cmd.TenantID, offset, refs)
	if err != nil {
		return fmt.Errorf("read the documents' customers: %w", err)
	}
	if cmd.SourceKind == creditapplication.SourceReceipt {
		// read here, unlocked, for its customer (immutable) to refuse another's before P; receipts.UpdateByID reads it
		// again under P for what it holds
		r, err := h.receipts.GetByID(ctx, cmd.TenantID, receipt.ID(cmd.SourceID))
		if errors.Is(err, receipt.ErrNotFound) { // the source's not-found, as an opening's or an invoice's (credit_source_not_found)
			return fmt.Errorf("%w: receipt %s", creditapplication.ErrNotFound, cmd.SourceID)
		}
		if err != nil {
			return err
		}
		if err := sourceOfParty(cmd.PartyID, r.CustomerLeadID()); err != nil {
			return err
		}
	} else {
		b, ok := seen[sourceDoc(cmd.SourceKind, cmd.SourceID)]
		if !ok {
			return fmt.Errorf("%w: %s %s", creditapplication.ErrNotFound, cmd.SourceKind, cmd.SourceID)
		}
		if err := sourceOfParty(cmd.PartyID, b.PartyID); err != nil {
			return err
		}
	}
	return targetsOfParty(seen, cmd.PartyID, cmd.Lines)
}

// useSource checks the lines against the source's credit, read under P ([creditapplication.CheckLines]: the source's
// refusals first, then each line): a receipt's money on account under its row lock ([receipt.Receipt.Credit], so a
// cancelled, pending or held receipt answers source_not_credit before any line; it then gives up the sum), an
// opening's or invoice's -outstanding (at least 1, else source_not_credit; an invoice whose receivable has not
// opened yet is [receivable.ErrOpening]; its receivable moves when the applications are inserted).
func (h ApplyCreditHandler) useSource(ctx context.Context, cmd ApplyCreditCommand, balances map[creditapplication.DocRef]creditapplication.Balance,
	appliedOn time.Time, sum int64, now time.Time) error {
	if cmd.SourceKind == creditapplication.SourceReceipt {
		return h.receipts.UpdateByID(ctx, cmd.TenantID, receipt.ID(cmd.SourceID), func(r *receipt.Receipt) (bool, error) {
			credit, noCredit := r.Credit()
			src := creditapplication.Source{Kind: creditapplication.SourceReceipt, ID: cmd.SourceID, PartyID: r.CustomerLeadID(),
				DocumentDate: r.ReceivedOn(), CreditPaise: credit, NoCredit: noCredit}
			if err := creditapplication.CheckLines(src, cmd.PartyID, balances, cmd.Lines, appliedOn); err != nil {
				return false, err
			}
			return true, r.UseCredit(sum, now)
		})
	}
	b := balances[sourceDoc(cmd.SourceKind, cmd.SourceID)]
	src := creditapplication.Source{Kind: cmd.SourceKind, ID: cmd.SourceID, PartyID: b.PartyID, DocumentDate: b.DocumentDate,
		CreditPaise: -b.OutstandingPaise}
	switch {
	case b.OrderSettling: // an invoice of an order whose cancel is not settled yet: frozen (order_settling, re-review N2)
		src.NoCredit = fmt.Errorf("%w: the invoice %s", creditapplication.ErrOrderSettling, cmd.SourceID)
	case b.ReceivableOpening: // issued, its receivable not open yet: no balance to apply (receivable_opening)
		src.NoCredit = fmt.Errorf("%w: the invoice's receivable has not opened yet", receivable.ErrOpening)
	case b.OutstandingPaise > -1:
		src.NoCredit = fmt.Errorf("%w: the %s owes %d", creditapplication.ErrSourceNotCredit, cmd.SourceKind, b.OutstandingPaise)
	}
	return creditapplication.CheckLines(src, cmd.PartyID, balances, cmd.Lines, appliedOn)
}

// sourceDoc is the ref of an opening or invoice source: its receivable is read as a document of the same kind.
func sourceDoc(kind creditapplication.SourceKind, id string) creditapplication.DocRef {
	return creditapplication.DocRef{Kind: creditapplication.TargetKind(kind), ID: id}
}

// lineRefs is the ref of each line's target, in line order.
func lineRefs(lines []creditapplication.Line) []creditapplication.DocRef {
	refs := make([]creditapplication.DocRef, len(lines), len(lines)+1)
	for i, l := range lines {
		refs[i] = creditapplication.DocRef{Kind: l.TargetKind, ID: l.TargetID}
	}
	return refs
}

// sourceOfParty refuses a source of a customer other than the party. The text names no customer: the caller may not
// be allowed to see the other one (lead scope, ADR 0075).
func sourceOfParty(partyID, customerLeadID string) error {
	if customerLeadID != partyID {
		return fmt.Errorf("%w: the source belongs to another customer", creditapplication.ErrNotSameParty)
	}
	return nil
}

// targetsOfParty refuses, from an unlocked read (seen), the first line whose target is not there or is another
// customer's, as a *settlement.LineError on target_id: a document's customer never changes and a document is never
// deleted, so the refusal stands under P too. Everything that can move (open, owed, the credit) is checked under P.
func targetsOfParty(seen map[creditapplication.DocRef]creditapplication.Balance, partyID string, lines []creditapplication.Line) error {
	for i, l := range lines {
		b, ok := seen[creditapplication.DocRef{Kind: l.TargetKind, ID: l.TargetID}]
		switch {
		case !ok:
			return &settlement.LineError{Index: i, Field: "target_id", Err: creditapplication.ErrNotFound}
		case b.PartyID != partyID:
			return &settlement.LineError{Index: i, Field: "target_id", Err: creditapplication.ErrNotSameParty}
		}
	}
	return nil
}

// creditRefs are the documents an apply reads: each line's target and, for an opening's or invoice's credit, the
// source itself (a receipt's is read by its own key).
func creditRefs(cmd ApplyCreditCommand) []creditapplication.DocRef {
	refs := lineRefs(cmd.Lines)
	if cmd.SourceKind != creditapplication.SourceReceipt {
		refs = append(refs, sourceDoc(cmd.SourceKind, cmd.SourceID))
	}
	return refs
}

// writeLocked is the write of one batch, run in a transaction that already holds the customer's money lock (P): the
// documents are read under P, the source checked against them (and a receipt gives up the lines' sum), and the batch
// added with its event, whose insert moves the receivables. The apply of one source and the apply of an import's credits
// (one batch per credit, in one customer's transaction) write through this one path.
func (h ApplyCreditHandler) writeLocked(ctx context.Context, cmd ApplyCreditCommand, offset int, appliedOn time.Time, batch *creditapplication.Batch,
	now time.Time) error {
	balances, err := h.balances.Balances(ctx, cmd.TenantID, offset, creditRefs(cmd))
	if err != nil {
		return fmt.Errorf("read the balances: %w", err)
	}
	if err := h.useSource(ctx, cmd, balances, appliedOn, batch.TotalPaise(), now); err != nil {
		return err
	}
	return h.apps.Add(ctx, batch)
}
