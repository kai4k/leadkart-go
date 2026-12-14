package settlement_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
)

type caseFile struct {
	Cases []struct {
		Name        string `json:"name"`
		CreditPaise int64  `json:"credit_paise"`
		Bills       []struct {
			ID               string `json:"id"`
			DueOn            string `json:"due_on"`
			BillDate         string `json:"bill_date"`
			OutstandingPaise int64  `json:"outstanding_paise"`
		} `json:"bills"`
		Want []struct {
			ID          string `json:"id"`
			AmountPaise int64  `json:"amount_paise"`
		} `json:"want"`
		LeftPaise int64 `json:"left_paise"`
	} `json:"cases"`
}

func day(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatalf("date %q: %v", s, err)
	}
	return d
}

func TestOldestFirst_SharedCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/oldest_first_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f caseFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range f.Cases {
		got[c.Name] = true
	}
	for _, name := range requiredCases {
		if !got[name] {
			t.Errorf("case table lacks the required case %q (truncated file?)", name)
		}
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			bills := make([]settlement.OpenBill, 0, len(c.Bills))
			for _, b := range c.Bills {
				bills = append(bills, settlement.OpenBill{ID: b.ID, DueOn: day(t, b.DueOn), BillDate: day(t, b.BillDate), OutstandingPaise: b.OutstandingPaise})
			}
			want := make([]settlement.Take, 0, len(c.Want))
			for _, w := range c.Want {
				want = append(want, settlement.Take{ID: w.ID, AmountPaise: w.AmountPaise})
			}
			takes, left := settlement.OldestFirst(c.CreditPaise, bills)
			if d := cmp.Diff(want, takes); d != "" {
				t.Errorf("takes (-want +got):\n%s", d)
			}
			if left != c.LeftPaise {
				t.Errorf("left = %d, want %d", left, c.LeftPaise)
			}
			if c.CreditPaise >= 0 {
				sum := left
				for _, tk := range takes {
					sum += tk.AmountPaise
				}
				if sum != c.CreditPaise {
					t.Errorf("takes + left = %d, want the credit %d", sum, c.CreditPaise)
				}
			}
		})
	}
}

func TestOldestFirst_DoesNotReorderTheCallersSlice(t *testing.T) {
	t.Parallel()
	bills := []settlement.OpenBill{
		{ID: "late", DueOn: day(t, "2026-02-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 100},
		{ID: "early", DueOn: day(t, "2026-01-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 100},
	}
	takes, _ := settlement.OldestFirst(150, bills)
	if len(takes) != 2 || takes[0].ID != "early" {
		t.Fatalf("takes = %+v", takes)
	}
	if bills[0].ID != "late" || bills[1].ID != "early" {
		t.Errorf("caller's slice reordered: %+v", bills)
	}
}

func TestLineError_UnwrapsAndNamesTheLine(t *testing.T) {
	t.Parallel()
	errX := errors.New(settlement.CodeExceedsCredit)
	var err error = &settlement.LineError{Index: 2, Field: "amount_paise", Err: errX}
	if !errors.Is(err, errX) {
		t.Error("LineError does not unwrap to its cause")
	}
	if !strings.Contains(err.Error(), "applications[2].amount_paise") {
		t.Errorf("Error() = %q", err.Error())
	}
}

// requiredCases are the case names the web and Orders read; a truncated file fails here.
var requiredCases = []string{
	"credit covers the older bill whole and part of the next",
	"same due date: the older bill date first",
	"same due and bill date: id order",
	"ids compare bytewise: uppercase before lowercase before multi-byte",
	"credit beyond every bill: the rest on account",
	"no credit takes nothing",
	"negative credit takes nothing",
	"a bill owing nothing is skipped",
	"no bills",
}

// TestCodes_AreTheWireVocabulary pins the refusal strings the web and Orders read.
func TestCodes_AreTheWireVocabulary(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		settlement.CodeExceedsCredit:         "exceeds_credit",
		settlement.CodeExceedsOutstanding:    "exceeds_outstanding",
		settlement.CodeNotSameParty:          "not_same_party",
		settlement.CodeTargetNotOpen:         "target_not_open",
		settlement.CodeSourceNotCredit:       "source_not_credit",
		settlement.CodeAlreadyReversed:       "already_reversed",
		settlement.CodeReversalNotReversible: "reversal_not_reversible",
		settlement.CodeAppliedBeforeDocument: "applied_before_document",
		settlement.CodeAlreadyCancelled:      "already_cancelled",
		settlement.CodeNothingToApply:        "nothing_to_apply",
	} {
		if got != want {
			t.Errorf("code = %q, want %q", got, want)
		}
	}
}
