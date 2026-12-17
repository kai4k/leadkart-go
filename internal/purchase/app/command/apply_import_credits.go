package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// SupplierNamer names the suppliers a confirm skipped.
type SupplierNamer interface {
	SupplierNames(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]string, error)
}

// The reasons a supplier is left out of a confirm.
const (
	// SkipChanged: the supplier's credits or bills moved since the preview (or the supplier is new since).
	SkipChanged = "changed"
	// SkipFailed: the supplier's write failed or was refused; it rolled back and the others stand.
	SkipFailed = "failed"
)

// ApplyImportCreditsCommand is the input of POST /purchase/imports/{importId}/credit-applications: the credits of one
// import applied oldest first for every supplier the fingerprint's preview covered.
type ApplyImportCreditsCommand struct {
	TenantID    tenant.ID
	ImportID    string
	Fingerprint string
	// Author is the confirmer: a member, or LeadKart's operator person inside the company's operator scope.
	Author creditapplication.Author
	// Today is the company's business day (the port's business clock): no application is dated after it.
	Today time.Time
}

// SkippedParty is a supplier the confirm left alone, with its name.
type SkippedParty struct {
	PartyID, PartyName string
	Reason             string
}

// ApplyImportCreditsResult is what the confirm wrote: the suppliers applied, the application entries written (one per
// credit and bill it settled) and their sum, and the suppliers it skipped, in party order.
type ApplyImportCreditsResult struct {
	AppliedParties int
	Applications   int
	AmountPaise    int64
	Skipped        []SkippedParty
}

// ApplyImportCreditsHandler applies an import's credits oldest first for every supplier ([settlement.ProposeParty]),
// one tenant transaction per supplier: the supplier's money lock (P) is taken first, as every money write does, the
// supplier's openings of the import are read under it and their digest compared with the preview's fingerprint, and
// only an unchanged supplier is written, one batch per credit, through the same write the ordinary apply uses
// ([ApplyCreditHandler.writeLocked]: the source gives up its credit and each bill is settled under its row lock, then
// the entries with their event, so every batch leaves the facts an ordinary application leaves). A supplier that moved is
// skipped and listed, never half applied; no transaction holds two suppliers' locks.
type ApplyImportCreditsHandler struct {
	apply   ApplyCreditHandler
	imports creditapplication.ImportReader
	names   SupplierNamer
	log     *slog.Logger
}

// NewApplyImportCreditsHandler wires the handler over the ordinary apply (its unit of work, money lock, repositories
// and clock), the import's reader and the suppliers' names.
func NewApplyImportCreditsHandler(apply ApplyCreditHandler, imports creditapplication.ImportReader, names SupplierNamer, log *slog.Logger) ApplyImportCreditsHandler {
	if imports == nil || names == nil || log == nil {
		panic("command: NewApplyImportCreditsHandler needs the import reader, the names and a logger")
	}
	return ApplyImportCreditsHandler{apply: apply, imports: imports, names: names, log: log}
}

// errPartyMoved is a supplier whose state is not the preview's: its transaction writes nothing.
var errPartyMoved = errors.New("purchase apply_import_credits: the supplier moved since the preview")

// Handle applies the import's credits. Refusals, nothing written: a fingerprint this package did not make is a field
// refusal of "fingerprint" ([settlement.ErrInvalidFingerprint]); an import the company has no opening payable of is
// [settlement.ErrImportNotFound]; an import whose suppliers propose no line is [settlement.ErrNothingToApply]. A
// cancelled context stops the loop and answers what was done.
func (h ApplyImportCreditsHandler) Handle(ctx context.Context, cmd ApplyImportCreditsCommand) (ApplyImportCreditsResult, error) {
	if err := requireTenant("apply import credits", cmd.TenantID); err != nil {
		return ApplyImportCreditsResult{}, err
	}
	if cmd.ImportID == "" {
		return ApplyImportCreditsResult{}, errors.New("purchase apply_import_credits: import id required")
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
		return ApplyImportCreditsResult{}, fmt.Errorf("purchase apply_import_credits: %w", err)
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
		entries, amount, err := h.applyParty(ctx, cmd, s.PartyID, want)
		switch {
		case err == nil:
			out.AppliedParties++
			out.Applications += entries
			out.AmountPaise += amount
		case errors.Is(err, errPartyMoved):
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: s.PartyID, Reason: SkipChanged})
		case ctx.Err() != nil: // cancelled mid-supplier: it rolled back, stop and answer what was done
			return h.named(ctx, cmd, out), nil
		default:
			h.log.ErrorContext(ctx, "purchase apply_import_credits: a supplier's credits were not applied", "party_id", s.PartyID, "err", err)
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: s.PartyID, Reason: SkipFailed})
		}
	}
	return h.named(ctx, cmd, out), nil
}

// named fills the skipped suppliers' names from one read; a failed read leaves them empty (the writes stand, so the
// answer still goes out).
func (h ApplyImportCreditsHandler) named(ctx context.Context, cmd ApplyImportCreditsCommand, out ApplyImportCreditsResult) ApplyImportCreditsResult {
	if len(out.Skipped) == 0 {
		return out
	}
	ids := make([]string, len(out.Skipped))
	for i, s := range out.Skipped {
		ids[i] = s.PartyID
	}
	names, err := h.names.SupplierNames(context.WithoutCancel(ctx), cmd.TenantID, ids)
	if err != nil {
		h.log.WarnContext(ctx, "purchase apply_import_credits: name the skipped suppliers", "err", err)
		return out
	}
	for i := range out.Skipped {
		out.Skipped[i].PartyName = names[out.Skipped[i].PartyID]
	}
	return out
}

// applyParty is one supplier's tenant transaction: the money lock first, the supplier's documents of the import re-read
// under it, their digest against the preview's (errPartyMoved writes nothing), then one batch per credit, dated the
// later of the credit's and its latest bill's date (never after the business day: the supplier fails). It answers the
// entries and the amount written.
func (h ApplyImportCreditsHandler) applyParty(ctx context.Context, cmd ApplyImportCreditsCommand, partyID string, want [8]byte) (entries int, amount int64, err error) {
	now := h.apply.now()
	err = h.apply.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		entries, amount = 0, 0 // a retried transaction counts again
		if err := h.apply.money.LockMoney(ctx, cmd.TenantID, partyID); err != nil {
			return fmt.Errorf("lock the supplier's money: %w", err)
		}
		docs, err := h.imports.ImportPartyDocuments(ctx, cmd.TenantID, cmd.ImportID, partyID)
		if err != nil {
			return fmt.Errorf("read the supplier's documents: %w", err)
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
				if d := billDates[l.TargetID]; d.After(appliedOn) {
					appliedOn = d
				}
				cl[i] = creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: l.TargetID, AmountPaise: l.AmountPaise}
			}
			appliedOn, err := applicationDate(appliedOn, cmd.Today)
			if err != nil {
				return err
			}
			one := ApplyCreditCommand{TenantID: cmd.TenantID, Author: cmd.Author, PartyID: partyID, SourceKind: creditapplication.SourceOpening,
				SourceID: batch.source, AppliedOn: appliedOn, Today: cmd.Today, Lines: cl}
			b, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: partyID, SourceKind: one.SourceKind,
				SourceID: one.SourceID, AppliedOn: appliedOn, Lines: cl, Author: cmd.Author, Now: now, NewID: h.apply.newID})
			if err != nil {
				return err
			}
			if err := h.apply.writeLocked(ctx, one, appliedOn, b, now); err != nil {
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
