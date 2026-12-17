package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// CustomerNamer names the customers a confirm skipped (the lead directory's contact read).
type CustomerNamer interface {
	Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error)
}

// The reasons a customer is left out of a confirm.
const (
	// SkipChanged: the customer's credits or bills moved since the preview (or the customer is new since).
	SkipChanged = settlement.SkipChanged
	// SkipFailed: the customer's write failed or was refused; it rolled back and the others stand.
	SkipFailed = settlement.SkipFailed
)

// ApplyImportCreditsCommand is the input of POST /orders/imports/{importId}/credit-applications: the credits of one
// import applied oldest first for every customer the fingerprint's preview covered. LeadIDs and RestrictLeads are the
// caller's lead scope: a customer outside it is never read or written.
type ApplyImportCreditsCommand struct {
	TenantID    tenant.ID
	ImportID    string
	Fingerprint string
	// Author is the confirmer: a member, or LeadKart's operator person inside the company's operator scope.
	Author        creditapplication.Author
	LeadIDs       []string
	RestrictLeads bool
}

// SkippedParty is a customer the confirm left alone, with the customer's name.
type SkippedParty struct {
	PartyID, PartyName string
	Reason             string
}

// ApplyImportCreditsResult is what the confirm wrote: the customers applied, the application entries written (one per
// credit and bill it settled) and their sum, and the customers it skipped, in party order. A run that used its time
// budget ([settlement.ImportBudget]) leaves Remaining customers: NextFingerprint is the fingerprint of what was not
// reached, to confirm again; both are zero when every customer was reached.
type ApplyImportCreditsResult struct {
	AppliedParties  int
	Applications    int
	AmountPaise     int64
	Skipped         []SkippedParty
	Remaining       int
	NextFingerprint string
}

// ApplyImportCreditsHandler applies an import's credits oldest first for every customer ([settlement.ProposeParty]),
// one transaction per customer: the customer's money lock (P) is taken first, as every money write does, the
// customer's documents of the import are read under it and their digest compared with the preview's fingerprint, and
// only an unchanged customer is written, one batch per credit (a credit of more than 100 lines in several), through the
// same write the ordinary apply uses ([ApplyCreditHandler.writeLocked]: its checks, its receivable moves and its event,
// so every batch leaves the facts an ordinary application leaves). A customer that moved is skipped and listed, never
// half applied; no transaction holds two customers' locks. The loop, the time budget and the answer are
// [settlement.ApplyImport]'s.
type ApplyImportCreditsHandler struct {
	apply   ApplyCreditHandler
	imports creditapplication.ImportReader
	names   CustomerNamer
	log     *slog.Logger
}

// NewApplyImportCreditsHandler wires the handler over the ordinary apply (its unit of work, money lock, repositories
// and clock), the import's reader and the customers' names.
func NewApplyImportCreditsHandler(apply ApplyCreditHandler, imports creditapplication.ImportReader, names CustomerNamer, log *slog.Logger) ApplyImportCreditsHandler {
	if imports == nil || names == nil || log == nil {
		panic("command: NewApplyImportCreditsHandler needs the import reader, the names and a logger")
	}
	return ApplyImportCreditsHandler{apply: apply, imports: imports, names: names, log: log}
}

// Handle applies the import's credits. Refusals, nothing written: a fingerprint this package did not make is a field
// refusal of "fingerprint" ([settlement.ErrInvalidFingerprint]); an import the company has no opening of is
// [settlement.ErrImportNotFound]; an import with no customer proposing a line is [settlement.ErrNothingToApply]. A
// cancelled context is its error, never an answer.
func (h ApplyImportCreditsHandler) Handle(ctx context.Context, cmd ApplyImportCreditsCommand) (ApplyImportCreditsResult, error) {
	if cmd.TenantID == "" || cmd.ImportID == "" {
		return ApplyImportCreditsResult{}, errors.New("orders apply_import_credits: tenant and import id required")
	}
	preview, err := settlement.ParseApplyFingerprint(cmd.Fingerprint)
	if err != nil {
		return ApplyImportCreditsResult{}, err
	}
	docs, err := h.imports.ImportDocuments(ctx, cmd.TenantID, cmd.ImportID)
	if err != nil {
		return ApplyImportCreditsResult{}, fmt.Errorf("orders apply_import_credits: %w", err)
	}
	var inScope func(string) bool
	if cmd.RestrictLeads {
		docs = settlement.InParties(docs, cmd.LeadIDs)
		allowed := make(map[string]struct{}, len(cmd.LeadIDs))
		for _, id := range cmd.LeadIDs {
			allowed[id] = struct{}{}
		}
		inScope = func(id string) bool { _, ok := allowed[id]; return ok }
	}
	today, offset, err := h.apply.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return ApplyImportCreditsResult{}, fmt.Errorf("orders apply_import_credits: %w", err)
	}
	res, err := settlement.ApplyImport(ctx, settlement.ImportApply{Preview: preview, Docs: docs, InScope: inScope, Today: today,
		Now: h.apply.clock.now,
		OnFailed: func(id string, err error) {
			h.log.ErrorContext(ctx, "orders apply_import_credits: a customer's credits were not applied", "party_id", id, "err", err)
		},
		ApplyParty: func(ctx context.Context, partyID string, want [8]byte) (settlement.PartyWork, error) {
			return h.applyParty(ctx, cmd, partyID, want, today, offset)
		}})
	if err != nil {
		return ApplyImportCreditsResult{}, err
	}
	out := ApplyImportCreditsResult{AppliedParties: res.AppliedParties, Applications: res.Applications, AmountPaise: res.AmountPaise,
		Remaining: res.Remaining, NextFingerprint: res.NextFingerprint}
	for _, s := range res.Skipped {
		out.Skipped = append(out.Skipped, SkippedParty{PartyID: s.PartyID, Reason: s.Reason})
	}
	return h.named(ctx, cmd, out), nil
}

// named fills the skipped customers' names from one directory read; a failed read leaves them empty (the writes
// stand, so the answer still goes out).
func (h ApplyImportCreditsHandler) named(ctx context.Context, cmd ApplyImportCreditsCommand, out ApplyImportCreditsResult) ApplyImportCreditsResult {
	if len(out.Skipped) == 0 {
		return out
	}
	ids := make([]string, len(out.Skipped))
	for i, s := range out.Skipped {
		ids[i] = s.PartyID
	}
	contacts, err := h.names.Contacts(context.WithoutCancel(ctx), tenancy.ID(cmd.TenantID), ids)
	if err != nil {
		h.log.WarnContext(ctx, "orders apply_import_credits: name the skipped customers", "err", err)
		return out
	}
	for i := range out.Skipped {
		out.Skipped[i].PartyName = contacts[out.Skipped[i].PartyID].Name
	}
	return out
}

// applyParty is one customer's transaction: the money lock, the customer's documents of the import re-read under it,
// planned against the preview's digest ([settlement.PlanParty]: [settlement.ErrPartyMoved] writes nothing), then each
// batch written. It answers the entries and the amount written.
func (h ApplyImportCreditsHandler) applyParty(ctx context.Context, cmd ApplyImportCreditsCommand, partyID string, want [8]byte, today time.Time,
	offset int) (work settlement.PartyWork, err error) {
	now := h.apply.clock.now().UTC()
	err = h.apply.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		work = settlement.PartyWork{} // a retried transaction counts again
		if err := h.apply.money.LockMoney(ctx, cmd.TenantID, partyID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		docs, err := h.imports.ImportPartyDocuments(ctx, cmd.TenantID, cmd.ImportID, partyID)
		if err != nil {
			return fmt.Errorf("read the customer's documents: %w", err)
		}
		batches, err := settlement.PlanParty(docs, today, want)
		if err != nil {
			return err
		}
		for _, batch := range batches {
			cl := make([]creditapplication.Line, len(batch.Lines))
			for i, l := range batch.Lines {
				cl[i] = creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: l.TargetID, AmountPaise: l.AmountPaise}
			}
			one := ApplyCreditCommand{TenantID: cmd.TenantID, Author: cmd.Author, PartyID: partyID, SourceKind: creditapplication.SourceOpening,
				SourceID: batch.SourceID, AppliedOn: batch.AppliedOn, Lines: cl}
			b, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: partyID, SourceKind: one.SourceKind,
				SourceID: one.SourceID, AppliedOn: batch.AppliedOn, Lines: cl, Author: cmd.Author, Now: now, NewID: h.apply.newID})
			if err != nil {
				return err
			}
			if err := h.apply.writeLocked(ctx, one, offset, batch.AppliedOn, b, now); err != nil {
				return err
			}
			work.Entries += len(cl)
			work.AmountPaise += b.TotalPaise()
		}
		return nil
	})
	return work, err
}
