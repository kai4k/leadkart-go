package settlement

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// ImportDocument is one opening balance of an import with what it owes now: the shape both modules read from their
// own opening table (orders: opening receivables joined to their receivable; purchase: opening payables). A negative
// OutstandingPaise is a credit; MayTakeCredit says the kind may be a bill (not an on-account opening), so a document
// with OutstandingPaise >= 1 is an open bill only when it is set.
type ImportDocument struct {
	PartyID          string
	ID               string
	Number           string
	MayTakeCredit    bool
	BillDate         time.Time
	DueOn            time.Time
	OutstandingPaise int64
}

// PartyStatesOf groups the documents into each party's state, sorted by party id: credits are the documents below
// zero, bills those of a kind that may take credit owing at least 1.
func PartyStatesOf(docs []ImportDocument) []PartyState {
	byParty := map[string]*PartyState{}
	for _, d := range docs {
		s := byParty[d.PartyID]
		if s == nil {
			s = &PartyState{PartyID: d.PartyID}
			byParty[d.PartyID] = s
		}
		switch {
		case d.OutstandingPaise < 0:
			s.Credits = append(s.Credits, Credit{ID: d.ID, BillDate: d.BillDate, CreditPaise: -d.OutstandingPaise})
		case d.MayTakeCredit && d.OutstandingPaise >= 1:
			s.Bills = append(s.Bills, OpenBill{ID: d.ID, DueOn: d.DueOn, BillDate: d.BillDate, OutstandingPaise: d.OutstandingPaise})
		}
	}
	out := make([]PartyState, 0, len(byParty))
	for _, s := range byParty {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b PartyState) int { return strings.Compare(a.PartyID, b.PartyID) })
	return out
}

// ProposalLine is one line of a party's proposal with the numbers people know the documents by.
type ProposalLine struct {
	SourceID, SourceNumber string
	TargetID, TargetNumber string
	TargetDueOn            time.Time
	AmountPaise            int64
}

// PartyProposal is what one party's credits would settle; only a party with a line has one.
type PartyProposal struct {
	PartyID         string
	AmountPaise     int64
	CreditLeftPaise int64
	Lines           []ProposalLine
}

// Proposal is the preview of one import: Fingerprint covers the parties that have a line (and only those: a party that
// proposes nothing is not part of what a person confirms), the totals count what the lines touch, CreditLeftPaise is
// the import's credit that stays on account after the proposal (every party), and Parties holds the parties with at
// least one line, by party id.
type Proposal struct {
	Fingerprint     string
	Credits         int // credits that at least one line draws on
	BillsSettled    int // bills that at least one line settles (wholly or in part)
	AmountPaise     int64
	CreditLeftPaise int64
	Parties         []PartyProposal
}

// OnOrBefore keeps the documents dated (bill date) on or before the company's business day: a later document can
// never be applied (an application is dated the later of its credit's and its bill's date and never after the
// business day), so no proposal reads it. The input is not changed.
func OnOrBefore(docs []ImportDocument, today time.Time) (kept []ImportDocument) {
	kept = make([]ImportDocument, 0, len(docs))
	for _, d := range docs {
		if !d.BillDate.After(today) {
			kept = append(kept, d)
		}
	}
	return kept
}

// ProposeImport proposes, party by party, the import's credits oldest first, and fingerprints the state it read of the
// parties that have a line. Documents dated after today (the company's business day) are left out ([OnOrBefore]); their
// credit counts in the credit left. ErrInvalidPartyID when a party id is not a canonical UUID.
func ProposeImport(docs []ImportDocument, today time.Time) (Proposal, error) {
	kept := OnOrBefore(docs, today)
	futureCredit := map[string]int64{} // credit dated after today, by party: it stays on account
	var futureTotal int64
	if len(kept) != len(docs) {
		inKept := make(map[string]struct{}, len(kept))
		for _, d := range kept {
			inKept[d.ID] = struct{}{}
		}
		for _, d := range docs {
			if _, ok := inKept[d.ID]; !ok && d.OutstandingPaise < 0 {
				futureCredit[d.PartyID] -= d.OutstandingPaise
				futureTotal -= d.OutstandingPaise
			}
		}
	}
	labels := make(map[string]ImportDocument, len(kept))
	for _, d := range kept {
		labels[d.ID] = d
	}
	p := Proposal{Parties: []PartyProposal{}, CreditLeftPaise: futureTotal}
	var proposing []PartyState
	for _, s := range PartyStatesOf(kept) {
		lines, left := ProposeParty(s)
		p.CreditLeftPaise += left
		if len(lines) == 0 {
			continue
		}
		proposing = append(proposing, s)
		pp := PartyProposal{PartyID: s.PartyID, CreditLeftPaise: left + futureCredit[s.PartyID], Lines: make([]ProposalLine, 0, len(lines))}
		sources, targets := map[string]bool{}, map[string]bool{}
		for _, l := range lines {
			src, dst := labels[l.SourceID], labels[l.TargetID]
			pp.Lines = append(pp.Lines, ProposalLine{SourceID: l.SourceID, SourceNumber: src.Number, TargetID: l.TargetID,
				TargetNumber: dst.Number, TargetDueOn: dst.DueOn, AmountPaise: l.AmountPaise})
			pp.AmountPaise += l.AmountPaise
			sources[l.SourceID], targets[l.TargetID] = true, true
		}
		p.Credits += len(sources)
		p.BillsSettled += len(targets)
		p.AmountPaise += pp.AmountPaise
		p.Parties = append(p.Parties, pp)
	}
	fp, err := Fingerprint(proposing)
	if err != nil {
		return Proposal{}, err
	}
	p.Fingerprint = fp
	return p, nil
}

// ErrImportNotFound is returned when the company has no opening of the import (404 import_not_found).
var ErrImportNotFound = errors.New("settlement: import not found")

// ErrNothingToApply is returned when the import's credits propose no line (409 nothing_to_apply).
var ErrNothingToApply = errors.New("settlement: nothing to apply")

// InParties keeps the documents of the given parties (a caller's lead scope); the input is not changed.
func InParties(docs []ImportDocument, partyIDs []string) []ImportDocument {
	keep := make(map[string]struct{}, len(partyIDs))
	for _, id := range partyIDs {
		keep[id] = struct{}{}
	}
	out := make([]ImportDocument, 0, len(docs))
	for _, d := range docs {
		if _, ok := keep[d.PartyID]; ok {
			out = append(out, d)
		}
	}
	return out
}
