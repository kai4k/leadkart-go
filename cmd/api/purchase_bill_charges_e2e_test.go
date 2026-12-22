//go:build integration

package main

// arch-test:no-timeout-needed — every request goes through the e2e rig, which bounds it

import (
	"net/http"
	"testing"

	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// discountedBill is an inter-state bill of 40 units at 50.00 less 10% trade discount (1,800.00), freight
// 100.00 at 18%, insurance 25.00 without GST and TCS 2.00: IGST 90.00 + 18.00, total 2,035.00.
func (r purchaseRig) discountedBill(t *testing.T) purchaseports.BillRequest {
	t.Helper()
	st, out := r.post(t, "/goods-receipts", r.receipt(r.placedOrder(t), 60, 0, 0))
	if st != http.StatusCreated {
		t.Fatalf("post receipt: %d %v", st, out)
	}
	grn, _ := out["id"].(string)
	r.waitStatus(t, "/goods-receipts/"+grn, "received")
	total := int64(203500)
	return purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/0042", BillDate: purchaseToday(), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40, TradeDiscountBps: 1000}},
		Charges: []purchaseports.BillChargeRequest{
			{Kind: "freight", AmountPaise: 10000, GSTRateBps: intPtr(1800)},
			{Kind: "insurance", AmountPaise: 2500},
		},
		TCSPaise: 200}
}

func TestE2E_PostBill_WithFreightDiscountAndTCSMatchesInvoice(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	req := r.discountedBill(t)

	tooHigh := req
	tooHigh.TCSPaise = 100000
	st, out := r.post(t, "/bills", tooHigh)
	wantPurchaseFieldError(t, "TCS above one percent", st, out, "tcs_paise", "tcs_too_high")

	st, out = r.post(t, "/bills", req)
	if st != http.StatusCreated {
		t.Fatalf("post bill: %d %v", st, out)
	}
	id, _ := out["id"].(string)
	b := r.get(t, "/bills/"+id)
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

func TestE2E_PostBill_MismatchAnswersComputedParts(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	req := r.discountedBill(t)
	wrong := int64(210000)
	req.InvoiceTotalPaise = &wrong
	st, out := r.post(t, "/bills", req)
	if st != http.StatusUnprocessableEntity || codeOf(out) != "invoice_total_mismatch" || out["computed_total_paise"] != float64(203500) {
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
