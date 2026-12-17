package settlement

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Credit is a party's credit document (a credit note or an unapplied receipt) that may be
// applied; CreditPaise is what is still unapplied and is always > 0.
type Credit struct {
	ID          string
	BillDate    time.Time
	CreditPaise int64
}

// PartyState is what one party owes and is owed at the moment it is read.
type PartyState struct {
	PartyID string
	Credits []Credit
	Bills   []OpenBill
}

// ProposedLine is one application the proposal makes: AmountPaise of credit SourceID
// settles bill TargetID.
type ProposedLine struct {
	SourceID, TargetID string
	AmountPaise        int64
}

// ProposeParty applies the party's credits, oldest credit first (bill date, then id), each
// against the open bills oldest first (OldestFirst's rule), the outstanding a credit took
// no longer available to the next. creditLeftPaise is the credit no bill could take. The
// caller's slices are not reordered or changed; lines is never nil. Bill ids within a
// party must be unique (a duplicate id would spend the wrong row; not checked here, the
// caller reads them from one table keyed by id).
func ProposeParty(s PartyState) (lines []ProposedLine, creditLeftPaise int64) {
	lines = []ProposedLine{}
	remaining := slices.Clone(s.Bills)
	credits := slices.Clone(s.Credits)
	slices.SortStableFunc(credits, compareCredits)
	for _, c := range credits {
		takes, left := OldestFirst(c.CreditPaise, remaining)
		for _, t := range takes {
			lines = append(lines, ProposedLine{SourceID: c.ID, TargetID: t.ID, AmountPaise: t.AmountPaise})
			i := slices.IndexFunc(remaining, func(b OpenBill) bool { return b.ID == t.ID })
			remaining[i].OutstandingPaise -= t.AmountPaise
		}
		creditLeftPaise += left
	}
	return lines, creditLeftPaise
}

func compareCredits(a, b Credit) int {
	return cmp.Or(a.BillDate.Compare(b.BillDate), strings.Compare(a.ID, b.ID))
}

// compareBills is OldestFirst's order: due date, bill date, id.
func compareBills(a, b OpenBill) int {
	return cmp.Or(a.DueOn.Compare(b.DueOn), a.BillDate.Compare(b.BillDate), strings.Compare(a.ID, b.ID))
}
