//go:build integration

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// arch-test:no-timeout-needed — every request goes through the http rig, which bounds it

func TestHTTP_PostBill_WithFreightDiscountAndTCSMatchesInvoice(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	req := r.DiscountedBill(t)

	tooHigh := req
	tooHigh.TCSPaise = 100000
	st, out := r.Post(t, "/bills", tooHigh)
	hosttest.WantPurchaseFieldError(t, "TCS above one percent", st, out, "tcs_paise", "tcs_too_high")

	st, out = r.Post(t, "/bills", req)
	if st != http.StatusCreated {
		t.Fatalf("post bill: %d %v", st, out)
	}
	id, _ := out["id"].(string)
	b := r.Get(t, "/bills/"+id)
	for k, want := range map[string]float64{"taxable_paise": 190000, "igst_paise": 10800, "discount_paise": 20000,
		"charges_taxable_paise": 10000, "charges_exempt_paise": 2500, "tcs_paise": 200, "round_off_paise": 0,
		"total_paise": 203500, "outstanding_paise": 203500} {
		if b[k] != want {
			t.Errorf("%s = %v, want %v", k, b[k], want)
		}
	}
	line, _ := b["lines"].([]any)[0].(map[string]any)
	if line["gross_paise"] != float64(200000) || line["discount_paise"] != float64(20000) || line["taxable_paise"] != float64(180000) ||
		line["trade_discount_bps"] != float64(1000) || line["rate_paise"] != float64(5000) {
		t.Errorf("line: %v", line)
	}
	charges, _ := b["charges"].([]any)
	if len(charges) != 2 {
		t.Fatalf("charges: %v", b["charges"])
	}
	freight, _ := charges[0].(map[string]any)
	insurance, _ := charges[1].(map[string]any)
	if freight["kind"] != "freight" || freight["gst_rate_bps"] != float64(1800) || freight["igst_paise"] != float64(1800) ||
		insurance["gst_rate_bps"] != nil || insurance["igst_paise"] != float64(0) {
		t.Errorf("charges: %v", charges)
	}
}

func TestHTTP_PostBill_MismatchAnswersComputedParts(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	req := r.DiscountedBill(t)
	wrong := int64(210000)
	req.InvoiceTotalPaise = &wrong
	st, out := r.Post(t, "/bills", req)
	if st != http.StatusUnprocessableEntity || hosttest.CodeOf(out) != "invoice_total_mismatch" || out["computed_total_paise"] != float64(203500) {
		t.Fatalf("mismatch: %d %v", st, out)
	}
	parts, _ := out["computed"].(map[string]any)
	for k, want := range map[string]float64{"lines_taxable_paise": 180000, "discount_paise": 20000, "charges_taxable_paise": 10000,
		"charges_exempt_paise": 2500, "tax_paise": 10800, "tcs_paise": 200, "round_off_paise": 0, "total_paise": 203500} {
		if parts[k] != want {
			t.Errorf("computed.%s = %v, want %v", k, parts[k], want)
		}
	}
}
