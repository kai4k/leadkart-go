package settlement_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
)

// partyN is the n-th party's canonical id.
func partyN(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// importOf is n parties of one credit of 1,000 and one bill of 600 each, all dated 2026-01.
func importOf(t *testing.T, n int) []settlement.ImportDocument {
	t.Helper()
	var docs []settlement.ImportDocument
	for i := 1; i <= n; i++ {
		docs = append(docs,
			settlement.ImportDocument{PartyID: partyN(i), ID: fmt.Sprintf("c%d", i), BillDate: day(t, "2026-01-01"), DueOn: day(t, "2026-01-01"), OutstandingPaise: -1000},
			settlement.ImportDocument{PartyID: partyN(i), ID: fmt.Sprintf("b%d", i), MayTakeCredit: true, BillDate: day(t, "2026-01-02"), DueOn: day(t, "2026-02-01"), OutstandingPaise: 600})
	}
	return docs
}

func fingerprintOf(t *testing.T, docs []settlement.ImportDocument, today time.Time) string {
	t.Helper()
	p, err := settlement.ProposeImport(docs, today)
	if err != nil {
		t.Fatal(err)
	}
	return p.Fingerprint
}

// stepClock advances by step on every read.
type stepClock struct {
	at   time.Time
	step time.Duration
}

func (c *stepClock) now() time.Time {
	c.at = c.at.Add(c.step)
	return c.at
}

func applyOf(t *testing.T, docs []settlement.ImportDocument, fp string, party func(context.Context, string, [8]byte) (settlement.PartyWork, error)) settlement.ImportApply {
	t.Helper()
	preview, err := settlement.ParseApplyFingerprint(fp)
	if err != nil {
		t.Fatal(err)
	}
	clock := &stepClock{at: time.Unix(0, 0)}
	return settlement.ImportApply{Preview: preview, Docs: docs, Today: day(t, "2026-12-31"), Now: clock.now, ApplyParty: party}
}

func ok(context.Context, string, [8]byte) (settlement.PartyWork, error) {
	return settlement.PartyWork{Entries: 1, AmountPaise: 600}, nil
}

// every party of the fingerprint is applied, skipped or remaining: the identity the answer must keep.
func requireIdentity(t *testing.T, fpParties int, r settlement.ImportApplyResult) {
	t.Helper()
	if got := r.AppliedParties + len(r.Skipped) + r.Remaining; got != fpParties {
		t.Fatalf("applied %d + skipped %d + remaining %d = %d, want %d", r.AppliedParties, len(r.Skipped), r.Remaining, got, fpParties)
	}
}

func TestProposeImport_FingerprintCoversOnlyThePartiesWithALine(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 2)
	docs = append(docs, settlement.ImportDocument{PartyID: partyN(3), ID: "c3", BillDate: day(t, "2026-01-01"), OutstandingPaise: -50}) // a credit, no bill
	got, err := settlement.ParseApplyFingerprint(fingerprintOf(t, docs, day(t, "2026-12-31")))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("fingerprint covers %d parties, want the 2 with a line", len(got))
	}
}

func TestProposeImport_ADocumentAfterTheBusinessDayIsLeftOut(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 1)
	docs[1].BillDate = day(t, "2026-12-30") // the only bill is after the business day
	docs[1].DueOn = day(t, "2027-01-30")
	p, err := settlement.ProposeImport(docs, day(t, "2026-06-01"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parties) != 0 || p.AmountPaise != 0 || p.CreditLeftPaise != 1000 {
		t.Fatalf("proposal %+v, want no party and the credit left", p)
	}
	docs = importOf(t, 1)
	docs[0].BillDate = day(t, "2026-12-30") // the credit is after the business day: it stays left
	p, _ = settlement.ProposeImport(docs, day(t, "2026-06-01"))
	if len(p.Parties) != 0 || p.CreditLeftPaise != 1000 {
		t.Fatalf("proposal %+v, want the future credit counted left", p)
	}
}

func TestApplyImport_AppliesEveryPartyOfTheFingerprint(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 3)
	r, err := settlement.ApplyImport(t.Context(), applyOf(t, docs, fingerprintOf(t, docs, day(t, "2026-12-31")), ok))
	if err != nil {
		t.Fatal(err)
	}
	if r.AppliedParties != 3 || r.Applications != 3 || r.AmountPaise != 1800 || len(r.Skipped) != 0 || r.Remaining != 0 || r.NextFingerprint != "" {
		t.Fatalf("result %+v", r)
	}
}

func TestApplyImport_APartyWhoseProposalIsGoneIsChanged(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 2)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	now := docs[:2] // party 2's bill was paid: it has no row now
	r, err := settlement.ApplyImport(t.Context(), applyOf(t, now, fp, ok))
	if err != nil {
		t.Fatal(err)
	}
	// party 1 has no line either now? it keeps its credit and bill: applied; party 2 is gone
	if r.AppliedParties != 1 || len(r.Skipped) != 1 || r.Skipped[0].PartyID != partyN(2) || r.Skipped[0].Reason != settlement.SkipChanged {
		t.Fatalf("result %+v, want party 2 changed", r)
	}
	requireIdentity(t, 2, r)
}

func TestApplyImport_ANewPartyIsIgnoredNotListed(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 2)
	fp := fingerprintOf(t, docs[:2], day(t, "2026-12-31")) // the preview saw party 1 only
	r, err := settlement.ApplyImport(t.Context(), applyOf(t, docs, fp, ok))
	if err != nil {
		t.Fatal(err)
	}
	if r.AppliedParties != 1 || len(r.Skipped) != 0 || r.Remaining != 0 {
		t.Fatalf("result %+v, want party 1 applied and party 2 neither applied nor listed", r)
	}
}

func TestApplyImport_NothingProposedLeftIsNothingToApply(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 1)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	_, err := settlement.ApplyImport(t.Context(), applyOf(t, docs[:1], fp, ok)) // only the credit is left
	if !errors.Is(err, settlement.ErrNothingToApply) {
		t.Fatalf("err = %v, want ErrNothingToApply", err)
	}
}

func TestApplyImport_APartyOutsideTheScopeIsNeverListed(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 2)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	in := applyOf(t, docs[:2], fp, ok) // the caller sees party 1 only
	in.InScope = func(id string) bool { return id == partyN(1) }
	r, err := settlement.ApplyImport(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.AppliedParties != 1 || len(r.Skipped) != 0 || r.Remaining != 0 {
		t.Fatalf("result %+v", r)
	}
}

func TestApplyImport_APartyThatMovedUnderTheLockIsChangedAndAFailedOneAlone(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 3)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	r, err := settlement.ApplyImport(t.Context(), applyOf(t, docs, fp, func(ctx context.Context, id string, want [8]byte) (settlement.PartyWork, error) {
		switch id {
		case partyN(1):
			return settlement.PartyWork{}, settlement.ErrPartyMoved
		case partyN(2):
			return settlement.PartyWork{}, errors.New("boom")
		}
		return ok(ctx, id, want)
	}))
	if err != nil {
		t.Fatal(err)
	}
	if r.AppliedParties != 1 || len(r.Skipped) != 2 || r.Skipped[0].Reason != settlement.SkipChanged || r.Skipped[1].Reason != settlement.SkipFailed {
		t.Fatalf("result %+v", r)
	}
	requireIdentity(t, 3, r)
}

// I1: a cancelled request answers the context error, not a 200 for the part it did.
func TestApplyImport_ACancelledContextIsAnErrorNotAnAnswer(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 5)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	ctx, cancel := context.WithCancel(t.Context())
	done := 0
	_, err := settlement.ApplyImport(ctx, applyOf(t, docs, fp, func(ctx context.Context, id string, want [8]byte) (settlement.PartyWork, error) {
		done++
		if done == 2 {
			cancel()
		}
		return ok(ctx, id, want)
	}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if done != 2 {
		t.Fatalf("%d parties tried, want the loop to stop after the cancel", done)
	}
}

func TestApplyImport_ACancelDuringAPartyIsAnErrorToo(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 1) // one party: only the last party is protected by the arm, an earlier one is caught by the next top-of-loop check
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	ctx, cancel := context.WithCancel(t.Context())
	_, err := settlement.ApplyImport(ctx, applyOf(t, docs, fp, func(context.Context, string, [8]byte) (settlement.PartyWork, error) {
		cancel()
		return settlement.PartyWork{}, context.Canceled
	}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled (not a failed party)", err)
	}
}

// I2: after the time budget no new party starts; the rest is counted and carried by a reduced fingerprint of what the person saw.
func TestApplyImport_TheTimeBudgetStopsTheLoopAndNextFingerprintCarriesTheRest(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 10)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	in := applyOf(t, docs, fp, ok)
	clock := &stepClock{at: time.Unix(0, 0), step: time.Second} // every read is a second: 6 s allows the first parties only
	in.Now = clock.now
	r, err := settlement.ApplyImport(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.AppliedParties < 1 || r.AppliedParties >= 10 || r.Remaining != 10-r.AppliedParties || r.NextFingerprint == "" {
		t.Fatalf("result %+v, want some parties applied and the rest remaining", r)
	}
	requireIdentity(t, 10, r)
	next, err := settlement.ParseApplyFingerprint(r.NextFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != r.Remaining {
		t.Fatalf("next fingerprint covers %d parties, want %d", len(next), r.Remaining)
	}
	for id, d := range next {
		if d != in.Preview[id] {
			t.Fatalf("party %s: next fingerprint changed its digest", id)
		}
	}
	// confirming it applies the rest and nothing else: the budget is never zero parties
	left := docs
	in2 := applyOf(t, left, r.NextFingerprint, ok)
	r2, err := settlement.ApplyImport(t.Context(), in2)
	if err != nil {
		t.Fatal(err)
	}
	requireIdentity(t, r.Remaining, r2)
}

func TestApplyImport_AtLeastOnePartyIsAlwaysTried(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 3)
	fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
	in := applyOf(t, docs, fp, ok)
	clock := &stepClock{at: time.Unix(0, 0), step: time.Hour}
	in.Now = clock.now
	r, err := settlement.ApplyImport(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.AppliedParties != 1 || r.Remaining != 2 {
		t.Fatalf("result %+v, want one party tried and two remaining", r)
	}
}

// I3: a credit of more than 100 lines is several batches of at most 100.
func TestPlanParty_SplitsACreditOfManyBillsIntoBatchesOfAtMost100(t *testing.T) {
	t.Parallel()
	for _, bills := range []int{100, 101, 250} {
		docs := []settlement.ImportDocument{{PartyID: partyN(1), ID: "credit", BillDate: day(t, "2026-01-01"), OutstandingPaise: -int64(bills)}}
		for i := 0; i < bills; i++ {
			docs = append(docs, settlement.ImportDocument{PartyID: partyN(1), ID: fmt.Sprintf("b%04d", i), MayTakeCredit: true,
				BillDate: day(t, "2026-01-02"), DueOn: day(t, "2026-02-01").AddDate(0, 0, i), OutstandingPaise: 1})
		}
		fp := fingerprintOf(t, docs, day(t, "2026-12-31"))
		want, _ := settlement.ParseApplyFingerprint(fp)
		batches, err := settlement.PlanParty(docs, day(t, "2026-12-31"), want[partyN(1)])
		if err != nil {
			t.Fatal(err)
		}
		lines := 0
		for _, b := range batches {
			if len(b.Lines) > settlement.MaxApplications || b.SourceID != "credit" || !b.AppliedOn.Equal(day(t, "2026-01-02")) {
				t.Fatalf("%d bills: batch %+v", bills, b)
			}
			lines += len(b.Lines)
		}
		if lines != bills || len(batches) != (bills+99)/100 {
			t.Fatalf("%d bills: %d lines in %d batches", bills, lines, len(batches))
		}
	}
}

func TestPlanParty_AMovedPartyIsErrPartyMoved(t *testing.T) {
	t.Parallel()
	docs := importOf(t, 1)
	want, _ := settlement.ParseApplyFingerprint(fingerprintOf(t, docs, day(t, "2026-12-31")))
	docs[1].OutstandingPaise = 500
	if _, err := settlement.PlanParty(docs, day(t, "2026-12-31"), want[partyN(1)]); !errors.Is(err, settlement.ErrPartyMoved) {
		t.Fatalf("err = %v, want ErrPartyMoved", err)
	}
	if _, err := settlement.PlanParty(nil, day(t, "2026-12-31"), want[partyN(1)]); !errors.Is(err, settlement.ErrPartyMoved) {
		t.Fatalf("err = %v, want ErrPartyMoved for a party with no documents", err)
	}
}

func TestParseApplyFingerprint_RefusesAsAFieldError(t *testing.T) {
	t.Parallel()
	for _, fp := range []string{"", "nope"} {
		_, err := settlement.ParseApplyFingerprint(fp)
		if !errors.Is(err, settlement.ErrInvalidFingerprint) {
			t.Fatalf("%q: err = %v", fp, err)
		}
	}
}
