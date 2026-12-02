package commercepolicy_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

// PUR-M4: the purchase tolerances are company settings whose defaults are the rules Purchase used as
// constants (no over-receipt, a 2% rate variance, a supplier invoice total within one rupee).
func TestPurchase_TolerancesAreSettingsWithTheOldDefaults(t *testing.T) {
	t.Parallel()
	d := commercepolicy.Default().Purchase
	if d.OverReceiptBps != 0 || d.RateToleranceBps != 200 || d.InvoiceTotalTolerancePaise != 100 {
		t.Fatalf("purchase defaults = %+v, want over-receipt 0, rate 200 bps, invoice total 100 paise", d)
	}
	res, errs := commercepolicy.Apply(commercepolicy.Default(), changes(t, map[string]any{
		"purchase.over_receipt_bps": 500, "purchase.rate_tolerance_bps": 300, "purchase.invoice_total_tolerance_paise": 200,
	}), reviewNow)
	if len(errs) != 0 {
		t.Fatalf("apply: %v", errs)
	}
	if got := res.Policy.Purchase; got.OverReceiptBps != 500 || got.RateToleranceBps != 300 || got.InvoiceTotalTolerancePaise != 200 {
		t.Errorf("applied = %+v", got)
	}
	for key, bad := range map[string]any{
		"purchase.over_receipt_bps": 10001, "purchase.rate_tolerance_bps": -1, "purchase.invoice_total_tolerance_paise": 10001,
	} {
		if _, errs := commercepolicy.Apply(commercepolicy.Default(), changes(t, map[string]any{key: bad}), reviewNow); len(errs) == 0 {
			t.Errorf("%s = %v accepted, want out of range", key, bad)
		}
	}
	// a stored policy from before the group reads the defaults
	p, err := commercepolicy.Decode([]byte(`{}`))
	if err != nil || p.Purchase != commercepolicy.Default().Purchase {
		t.Errorf("decode {} = %+v, %v", p.Purchase, err)
	}
}

// GOR-M13: the tolerances cannot switch the controls off (at most 10% over-receipt, 20% rate variance),
// and changing them needs the tax-manage permission, like the other money controls.
func TestPurchase_TolerancesAreCappedAndNeedTaxManage(t *testing.T) {
	t.Parallel()
	for key, value := range map[string]int{
		"purchase.over_receipt_bps": commercepolicy.MaxOverReceiptBps, "purchase.rate_tolerance_bps": commercepolicy.MaxRateToleranceBps,
	} {
		if _, errs := commercepolicy.Apply(commercepolicy.Default(), changes(t, map[string]any{key: value}), reviewNow); len(errs) != 0 {
			t.Errorf("%s = %d (the cap) refused: %v", key, value, errs)
		}
		if _, errs := commercepolicy.Apply(commercepolicy.Default(), changes(t, map[string]any{key: value + 1}), reviewNow); len(errs) == 0 {
			t.Errorf("%s = %d (past the cap) accepted", key, value+1)
		}
		if !commercepolicy.RequiresTaxManage([]string{key}) {
			t.Errorf("%s does not need the tax-manage permission", key)
		}
	}
	if !commercepolicy.RequiresTaxManage([]string{"purchase.invoice_total_tolerance_paise"}) {
		t.Error("purchase.invoice_total_tolerance_paise does not need the tax-manage permission")
	}
}
