package settlement_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
)

func TestProposeImport_PerPartyTotalsAndLabels(t *testing.T) {
	t.Parallel()
	docs := []settlement.ImportDocument{
		{PartyID: partyA, ID: "c1", Number: "OA-1", BillDate: day(t, "2026-01-01"), DueOn: day(t, "2026-01-01"), OutstandingPaise: -1000},
		{PartyID: partyA, ID: "b1", Number: "B-1", MayTakeCredit: true, BillDate: day(t, "2026-01-02"), DueOn: day(t, "2026-02-01"), OutstandingPaise: 600},
		{PartyID: partyA, ID: "b2", Number: "B-2", MayTakeCredit: true, BillDate: day(t, "2026-01-03"), DueOn: day(t, "2026-03-01"), OutstandingPaise: 800},
		{PartyID: partyB, ID: "c2", Number: "CN-1", MayTakeCredit: true, BillDate: day(t, "2026-01-01"), DueOn: day(t, "2026-01-01"), OutstandingPaise: -300},
		{PartyID: partyB, ID: "b3", Number: "B-3", MayTakeCredit: true, BillDate: day(t, "2026-01-02"), DueOn: day(t, "2026-02-01"), OutstandingPaise: 500},
	}
	p, err := settlement.ProposeImport(docs, day(t, "2026-12-31"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Fingerprint == "" {
		t.Fatal("no fingerprint")
	}
	if p.Credits != 2 || p.BillsSettled != 3 || p.AmountPaise != 1300 || p.CreditLeftPaise != 0 || len(p.Parties) != 2 {
		t.Fatalf("totals %+v", p)
	}
	want := []settlement.ProposalLine{
		{SourceID: "c1", SourceNumber: "OA-1", TargetID: "b1", TargetNumber: "B-1", TargetDueOn: day(t, "2026-02-01"), AmountPaise: 600},
		{SourceID: "c1", SourceNumber: "OA-1", TargetID: "b2", TargetNumber: "B-2", TargetDueOn: day(t, "2026-03-01"), AmountPaise: 400},
	}
	if d := cmp.Diff(want, p.Parties[0].Lines); d != "" {
		t.Fatal(d)
	}
	if p.Parties[0].PartyID != partyA || p.Parties[0].AmountPaise != 1000 {
		t.Fatalf("party %+v", p.Parties[0])
	}
}

func TestProposeImport_CreditWithoutBillsStaysLeft(t *testing.T) {
	t.Parallel()
	docs := []settlement.ImportDocument{
		{PartyID: partyA, ID: "c1", BillDate: day(t, "2026-01-01"), OutstandingPaise: -700},
	}
	p, err := settlement.ProposeImport(docs, day(t, "2026-12-31"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parties) != 0 || p.CreditLeftPaise != 700 || p.Credits != 0 {
		t.Fatalf("%+v", p)
	}
	if p.Fingerprint == "" {
		t.Fatal("the fingerprint still covers the party")
	}
}

func TestProposeImport_OnAccountNeverTakesCredit(t *testing.T) {
	t.Parallel()
	docs := []settlement.ImportDocument{
		{PartyID: partyA, ID: "c1", BillDate: day(t, "2026-01-01"), OutstandingPaise: -700},
		{PartyID: partyA, ID: "oa", MayTakeCredit: false, BillDate: day(t, "2026-01-01"), OutstandingPaise: 50},
	}
	p, err := settlement.ProposeImport(docs, day(t, "2026-12-31"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parties) != 0 || p.CreditLeftPaise != 700 {
		t.Fatalf("%+v", p)
	}
}

func TestPartyStatesOf_GroupsByParty(t *testing.T) {
	t.Parallel()
	docs := []settlement.ImportDocument{
		{PartyID: partyB, ID: "b3", MayTakeCredit: true, OutstandingPaise: 5},
		{PartyID: partyA, ID: "c1", OutstandingPaise: -1},
		{PartyID: partyB, ID: "c2", OutstandingPaise: -2},
	}
	got := settlement.PartyStatesOf(docs)
	if len(got) != 2 || got[0].PartyID != partyA || got[1].PartyID != partyB || len(got[1].Credits) != 1 || len(got[1].Bills) != 1 {
		t.Fatalf("%+v", got)
	}
}
