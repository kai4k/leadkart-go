package settlement

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
)

// ImportBudget is how long a confirm starts new parties: the BFF gives up on a request 10 s after sending it, which
// cancels the request here, so a run must end well before that and hand the rest back ([ImportApplyResult.Remaining]).
// No new party is started once a run has lasted this long, and a party's own transaction takes milliseconds.
const ImportBudget = 6 * time.Second

// The reasons a party is left out of a confirm.
const (
	// SkipChanged: the party's credits or bills moved since the preview, or it proposes nothing now.
	SkipChanged = "changed"
	// SkipFailed: the party's write failed or was refused; it rolled back alone and the others stand.
	SkipFailed = "failed"
)

// ErrPartyMoved is a party whose state under its lock is not the preview's: its transaction writes nothing.
var ErrPartyMoved = errors.New("settlement: the party moved since the preview")

// ParseApplyFingerprint reads the fingerprint of a confirm; a string this package did not make is a field refusal of
// "fingerprint" (code required when empty, else invalid), wrapping [ErrInvalidFingerprint].
func ParseApplyFingerprint(fp string) (map[string][8]byte, error) {
	preview, err := ParseFingerprint(fp)
	if err != nil {
		code := "invalid"
		if fp == "" {
			code = "required"
		}
		return nil, fieldcheck.Invalid(ErrInvalidFingerprint, "fingerprint", code, "not a fingerprint of a preview")
	}
	return preview, nil
}

// Batch is one application batch of a party's proposal: lines of one credit, at most [MaxApplications], dated the
// later of the credit's and the lines' bill dates (never after the business day: later documents are left out).
type Batch struct {
	SourceID  string
	AppliedOn time.Time
	Lines     []ProposedLine
}

// PlanParty is a party's write, planned from the documents read under its lock: the documents after today are left
// out, their digest must be want (else [ErrPartyMoved], also when the party has no document left), and the proposal's
// lines are grouped by credit in the order the proposal spends them, a credit with more than [MaxApplications] lines in
// several batches.
func PlanParty(docs []ImportDocument, today time.Time, want [8]byte) ([]Batch, error) {
	kept := OnOrBefore(docs, today)
	states := PartyStatesOf(kept)
	if len(states) != 1 || PartyDigest(states[0]) != want {
		return nil, ErrPartyMoved
	}
	lines, _ := ProposeParty(states[0])
	billDates := make(map[string]time.Time, len(kept))
	for _, d := range kept {
		billDates[d.ID] = d.BillDate
	}
	var out []Batch
	for i := 0; i < len(lines); {
		j := i
		for j < len(lines) && lines[j].SourceID == lines[i].SourceID {
			j++
		}
		for chunk := range slices.Chunk(lines[i:j], MaxApplications) {
			b := Batch{SourceID: lines[i].SourceID, AppliedOn: billDates[lines[i].SourceID], Lines: slices.Clone(chunk)}
			for _, l := range chunk {
				if d := billDates[l.TargetID]; d.After(b.AppliedOn) {
					b.AppliedOn = d
				}
			}
			out = append(out, b)
		}
		i = j
	}
	return out, nil
}

// PartyWork is what one party's transaction wrote: the entries and their sum.
type PartyWork struct {
	Entries     int
	AmountPaise int64
}

// SkippedParty is a party the confirm left alone.
type SkippedParty struct {
	PartyID string
	Reason  string
}

// ImportApplyResult is what a confirm did. Every party of the fingerprint the caller may see is in exactly one of:
// applied, Skipped, or Remaining. NextFingerprint is the fingerprint reduced to the parties not reached (with the
// digests the person saw); it and Remaining are zero when every party was reached.
type ImportApplyResult struct {
	AppliedParties  int
	Applications    int
	AmountPaise     int64
	Skipped         []SkippedParty
	Remaining       int
	NextFingerprint string
}

// ImportApply is one confirm of an import, party by party. The module gives the documents it read unlocked (already
// narrowed to the caller's scope) and the one-party transaction; the loop, the time budget and the answer are here, so
// both modules answer the same way.
type ImportApply struct {
	Preview map[string][8]byte // the fingerprint's parties, [ParseApplyFingerprint]
	Docs    []ImportDocument   // the import's unlocked read, in the caller's scope
	InScope func(partyID string) bool
	Today   time.Time // the company's business day
	Now     func() time.Time
	// OnFailed is told of a party whose write failed or was refused, with its error (the module logs it).
	OnFailed func(partyID string, err error)
	// ApplyParty runs one party's transaction under its money lock: it re-reads the party, plans it with [PlanParty]
	// (want is the preview's digest) and writes. [ErrPartyMoved] writes nothing and lists the party as changed; any
	// other error rolls the party back and lists it as failed, unless the request's context ended (then the confirm
	// stops with that error).
	ApplyParty func(ctx context.Context, partyID string, want [8]byte) (PartyWork, error)
}

// ApplyImport applies the parties of the fingerprint one after another, each in its own transaction. A cancelled
// context returns its error (the parties already written stand; a retry carries on with the rest). [ErrNothingToApply]
// when no party proposes a line any more. A party of the fingerprint that proposes nothing, or something else, now is
// changed; a party with a proposal that is not in the fingerprint is ignored (the next preview offers it). The caller
// narrows what it lists to its scope: a fingerprint party outside it is neither applied, listed nor counted.
func ApplyImport(ctx context.Context, in ImportApply) (ImportApplyResult, error) {
	proposing := map[string]PartyState{}
	for _, s := range PartyStatesOf(OnOrBefore(in.Docs, in.Today)) {
		if lines, _ := ProposeParty(s); len(lines) > 0 {
			proposing[s.PartyID] = s
		}
	}
	if len(proposing) == 0 {
		return ImportApplyResult{}, ErrNothingToApply
	}
	ids := make([]string, 0, len(in.Preview))
	for id := range in.Preview {
		if in.InScope == nil || in.InScope(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)

	var out ImportApplyResult
	rest := map[string][8]byte{}
	start, tried := in.Now(), 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return ImportApplyResult{}, err
		}
		want := in.Preview[id]
		if tried > 0 && in.Now().Sub(start) >= ImportBudget {
			rest[id] = want
			continue
		}
		tried++
		s, ok := proposing[id]
		if !ok || PartyDigest(s) != want { // gone, or moved before the lock: no transaction
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: id, Reason: SkipChanged})
			continue
		}
		work, err := in.ApplyParty(ctx, id, want)
		switch {
		case err == nil:
			out.AppliedParties++
			out.Applications += work.Entries
			out.AmountPaise += work.AmountPaise
		case errors.Is(err, ErrPartyMoved):
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: id, Reason: SkipChanged})
		case ctx.Err() != nil: // cut mid-party: it rolled back or its answer is lost; never answer 200 for a cut run
			return ImportApplyResult{}, ctx.Err()
		default:
			if in.OnFailed != nil {
				in.OnFailed(id, err)
			}
			out.Skipped = append(out.Skipped, SkippedParty{PartyID: id, Reason: SkipFailed})
		}
	}
	if len(rest) > 0 {
		fp, err := FingerprintOfDigests(rest)
		if err != nil {
			return ImportApplyResult{}, err
		}
		out.Remaining, out.NextFingerprint = len(rest), fp
	}
	return out, nil
}
