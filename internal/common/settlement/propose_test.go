package settlement_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
)

func TestProposeParty_OneCreditTwoBills(t *testing.T) {
	t.Parallel()
	s := settlement.PartyState{
		PartyID: "p",
		Credits: []settlement.Credit{{ID: "c1", BillDate: day(t, "2026-01-01"), CreditPaise: 1000}},
		Bills: []settlement.OpenBill{
			{ID: "b2", DueOn: day(t, "2026-03-01"), BillDate: day(t, "2026-02-01"), OutstandingPaise: 800},
			{ID: "b1", DueOn: day(t, "2026-02-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 600},
		},
	}
	lines, left := settlement.ProposeParty(s)
	want := []settlement.ProposedLine{{SourceID: "c1", TargetID: "b1", AmountPaise: 600}, {SourceID: "c1", TargetID: "b2", AmountPaise: 400}}
	if d := cmp.Diff(want, lines); d != "" || left != 0 {
		t.Fatalf("lines diff %s left %d", d, left)
	}
}

func TestProposeParty_SeveralCredits(t *testing.T) {
	t.Parallel()
	s := settlement.PartyState{
		PartyID: "p",
		Credits: []settlement.Credit{
			{ID: "c2", BillDate: day(t, "2026-02-01"), CreditPaise: 900},
			{ID: "c1", BillDate: day(t, "2026-01-01"), CreditPaise: 500},
		},
		Bills: []settlement.OpenBill{
			{ID: "b1", DueOn: day(t, "2026-03-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 600},
			{ID: "b2", DueOn: day(t, "2026-04-01"), BillDate: day(t, "2026-01-02"), OutstandingPaise: 700},
		},
	}
	lines, left := settlement.ProposeParty(s)
	want := []settlement.ProposedLine{
		{SourceID: "c1", TargetID: "b1", AmountPaise: 500},
		{SourceID: "c2", TargetID: "b1", AmountPaise: 100},
		{SourceID: "c2", TargetID: "b2", AmountPaise: 700},
	}
	if d := cmp.Diff(want, lines); d != "" || left != 100 {
		t.Fatalf("lines diff %s left %d", d, left)
	}
	if s.Bills[0].OutstandingPaise != 600 || s.Credits[0].ID != "c2" {
		t.Fatal("input mutated")
	}
}

func TestProposeParty_NoBills(t *testing.T) {
	t.Parallel()
	s := settlement.PartyState{PartyID: "p", Credits: []settlement.Credit{
		{ID: "c1", BillDate: day(t, "2026-01-01"), CreditPaise: 500},
		{ID: "c2", BillDate: day(t, "2026-01-02"), CreditPaise: 250},
	}}
	lines, left := settlement.ProposeParty(s)
	if len(lines) != 0 || left != 750 {
		t.Fatalf("lines %v left %d", lines, left)
	}
}
