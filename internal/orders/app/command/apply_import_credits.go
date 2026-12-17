package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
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
	SkipChanged = "changed"
	// SkipFailed: the customer's write failed or was refused; it rolled back and the others stand.
	SkipFailed = "failed"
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
// credit and bill it settled) and their sum, and the customers it skipped, in party order.
type ApplyImportCreditsResult struct {
	AppliedParties int
	Applications   int
	AmountPaise    int64
	Skipped        []SkippedParty
}

// ApplyImportCreditsHandler applies an import's credits oldest first for every customer ([settlement.ProposeParty]),
// one transaction per customer: the customer's money lock (P) is taken first, as every money write does, the
// customer's documents of the import are read under it and their digest compared with the preview's fingerprint, and
// only an unchanged customer is written, one batch per credit, through the same write the ordinary apply uses
// ([ApplyCreditHandler.writeLocked]: its checks, its receivable moves and its event, so every batch leaves the facts
// an ordinary application leaves). A customer that moved is skipped and listed, never half applied; no transaction
// holds two customers' locks.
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

// errPartyMoved is a customer whose state is not the preview's: its transaction writes nothing.
var errPartyMoved = errors.New("orders apply_import_credits: the customer moved since the preview")

// Handle applies the import's credits. Refusals, nothing written: a fingerprint this package did not make is a field
// refusal of "fingerprint" ([settlement.ErrInvalidFingerprint]); an import the company has no opening of is
// [settlement.ErrImportNotFound]; an import whose customers propose no line is [settlement.ErrNothingToApply]. A
// cancelled context stops the loop and answers what was done.
func (h ApplyImportCreditsHandler) Handle(ctx context.Context, cmd ApplyImportCreditsCommand) (ApplyImportCreditsResult, error) {
	if cmd.TenantID == "" || cmd.ImportID == "" {
		return ApplyImportCreditsResult{}, errors.New("orders apply_import_credits: tenant and import id required")
	}
	preview, err := settlement.ParseFingerprint(cmd.Fingerprint)
	if err != nil {
		code := "invalid"
		if cmd.Fingerprint == "" {
			code = "required"
		}
		return ApplyImportCreditsResult{}, fieldcheck.Invalid(settlement.ErrInvalidFingerprint, "fingerprint", code, "not a fingerprint of a preview")
	}
	docs, err := h.imports.ImportDocuments(ctx, cmd.TenantID, cmd.ImportID)
	if err != nil {
		return ApplyImportCreditsResult{}, fmt.Errorf("orders apply_import_credits: %w", err)
	}
	if cmd.RestrictLeads {
		docs = settlement.InParties(docs, cmd.LeadIDs)
	}
	var proposing []settlement.PartyState
	for _, s := range settlement.PartyStatesOf(docs) {
		if lines, _ := settlement.ProposeParty(s); len(lines) > 0 {
			proposing = append(proposing, s)
		}
	}
	if len(proposing) == 0 {
		return ApplyImportCreditsResult{}, settlement.ErrNothingToApply
	}
	today, offset, err := h.apply.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return ApplyImportCreditsResult{}, fmt.Errorf("orders apply_import_credits: %w", err)
	}

	var out ApplyImportCreditsResult
	for _, s := range proposing {
		if ctx.Err() != nil {
			break
		}
		want, covered := preview[s.PartyID]
		if !covered || settlement.PartyDigest(s) != want { // new, or moved before the lock: no transaction
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: s.PartyID, Reason: SkipChanged})
			continue
		}
		entries, amount, err := h.applyParty(ctx, cmd, s.PartyID, want, today, offset)
		switch {
		case err == nil:
			out.AppliedParties++
			out.Applications += entries
			out.AmountPaise += amount
		case errors.Is(err, errPartyMoved):
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: s.PartyID, Reason: SkipChanged})
		case ctx.Err() != nil: // cancelled mid-party: it rolled back, stop and answer what was done
			return h.named(ctx, cmd, out), nil
		default:
			h.log.ErrorContext(ctx, "orders apply_import_credits: a customer's credits were not applied", "party_id", s.PartyID, "err", err)
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: s.PartyID, Reason: SkipFailed})
		}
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
// their digest against the preview's (errPartyMoved writes nothing), then one batch per credit, dated the later of the
// credit's and its latest target's bill date (never after the business day: the customer fails). It answers the entries
// and the amount written.
func (h ApplyImportCreditsHandler) applyParty(ctx context.Context, cmd ApplyImportCreditsCommand, partyID string, want [8]byte, today time.Time,
	offset int) (entries int, amount int64, err error) {
	now := h.apply.clock.now().UTC()
	err = h.apply.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		entries, amount = 0, 0 // a retried transaction counts again
		if err := h.apply.money.LockMoney(ctx, cmd.TenantID, partyID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		docs, err := h.imports.ImportPartyDocuments(ctx, cmd.TenantID, cmd.ImportID, partyID)
		if err != nil {
			return fmt.Errorf("read the customer's documents: %w", err)
		}
		states := settlement.PartyStatesOf(docs)
		if len(states) != 1 || settlement.PartyDigest(states[0]) != want {
			return errPartyMoved
		}
		lines, _ := settlement.ProposeParty(states[0])
		billDates := make(map[string]time.Time, len(docs))
		for _, d := range docs {
			billDates[d.ID] = d.BillDate
		}
		for _, batch := range batchesOf(lines) {
			appliedOn := billDates[batch.source]
			cl := make([]creditapplication.Line, len(batch.lines))
			for i, l := range batch.lines {
				appliedOn = laterDay(appliedOn, billDates[l.TargetID])
				cl[i] = creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: l.TargetID, AmountPaise: l.AmountPaise}
			}
			appliedOn, err := notAfter(today, appliedOn)
			if err != nil {
				return err
			}
			one := ApplyCreditCommand{TenantID: cmd.TenantID, Author: cmd.Author, PartyID: partyID, SourceKind: creditapplication.SourceOpening,
				SourceID: batch.source, AppliedOn: appliedOn, Lines: cl}
			b, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: partyID, SourceKind: one.SourceKind,
				SourceID: one.SourceID, AppliedOn: appliedOn, Lines: cl, Author: cmd.Author, Now: now, NewID: h.apply.newID})
			if err != nil {
				return err
			}
			if err := h.apply.writeLocked(ctx, one, offset, appliedOn, b, now); err != nil {
				return err
			}
			entries += len(cl)
			amount += b.TotalPaise()
		}
		return nil
	})
	return entries, amount, err
}

// creditBatch is one credit's lines, in the proposal's order.
type creditBatch struct {
	source string
	lines  []settlement.ProposedLine
}

// batchesOf groups a proposal's lines by credit, the credits in the order the proposal spends them.
func batchesOf(lines []settlement.ProposedLine) []creditBatch {
	var out []creditBatch
	for _, l := range lines {
		if n := len(out); n > 0 && out[n-1].source == l.SourceID {
			out[n-1].lines = append(out[n-1].lines, l)
			continue
		}
		out = append(out, creditBatch{source: l.SourceID, lines: []settlement.ProposedLine{l}})
	}
	return out
}

func laterDay(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
