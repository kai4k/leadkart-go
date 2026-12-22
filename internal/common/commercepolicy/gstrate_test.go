package commercepolicy_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

// gstrate.go's rate validation (GSTRateCode, IsGSTSlab, SameRate, CheckDate) is
// already exercised through TestCheckGSTRate and TestValidate_RejectsDuplicateGSTRates.
// What no test reaches is the seeded label, the sort order and the copy contract
// of the slab list. These pin those three.

func TestGSTSlabsBps_IsACopy(t *testing.T) {
	t.Parallel()
	got := commercepolicy.GSTSlabsBps()
	if len(got) == 0 {
		t.Fatal("GSTSlabsBps() returned nothing")
	}
	// The returned slice must be a copy: mutating it must not change the
	// process-wide slab set IsGSTSlab reads.
	got[0] = 9999
	if commercepolicy.IsGSTSlab(9999) {
		t.Error("GSTSlabsBps returned the internal slice, not a copy")
	}
}

func TestStatutoryGSTLabel(t *testing.T) {
	t.Parallel()
	cases := map[int]string{0: "GST 0%", 500: "GST 5%", 1800: "GST 18%", 4000: "GST 40%"}
	for bps, want := range cases {
		if got := commercepolicy.StatutoryGSTLabel(bps); got != want {
			t.Errorf("StatutoryGSTLabel(%d) = %q want %q", bps, got, want)
		}
	}
}

func TestSortGSTRates(t *testing.T) {
	t.Parallel()
	rates := []commercepolicy.GSTRate{
		{ID: "z", RateBps: 1800, Label: "GST 18%"},
		{ID: "b", RateBps: 500, Label: "GST 5%"},
		{ID: "a", RateBps: 500, Label: "GST 5%"}, // ties on rate+label, ID breaks it
		{ID: "c", RateBps: 0, Label: "GST 0%"},
	}
	commercepolicy.SortGSTRates(rates)
	want := []string{"c", "a", "b", "z"}
	for i, w := range want {
		if rates[i].ID != w {
			t.Fatalf("SortGSTRates order = %v want %v", rateIDs(rates), want)
		}
	}
}

func rateIDs(rates []commercepolicy.GSTRate) []string {
	ids := make([]string, len(rates))
	for i, r := range rates {
		ids[i] = r.ID
	}
	return ids
}
