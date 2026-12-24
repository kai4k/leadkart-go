//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
// Postgres; virtual time cannot model that.

// Cancelling a goods receipt end to end (design X4E): stock, packing material and the order go back, or the
// cancellation is refused and nothing moved.

package host_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// receivedMixed posts a receipt of 60 units of the product and 300 cartons, and returns it once received.
func receivedMixed(t *testing.T, r hosttest.PurchaseRig) (grn, order, material, batch string) {
	t.Helper()
	st, mat := r.Post(t, "/materials", purchaseports.MaterialRequest{Name: hosttest.Ptr("Carton 10x10"), Unit: hosttest.Ptr("nos"), HSN: hosttest.Ptr("4819"), GSTRateBps: hosttest.IntPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, mat)
	}
	material, _ = mat["id"].(string)
	st, po := r.Post(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: r.SupplierID, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: r.ProductID, OrderedQty: 100, RatePaise: 5000}, {Kind: "material", ItemID: material, OrderedQty: 300, RatePaise: 200}}})
	if st != http.StatusCreated {
		t.Fatalf("create order: %d %v", st, po)
	}
	order, _ = po["id"].(string)
	if st, po = r.Post(t, "/orders/"+order+"/placements", nil); st != http.StatusOK {
		t.Fatalf("place order: %d %v", st, po)
	}
	req := r.Receipt(order, 60, 0, 0)
	req.Lines = append(req.Lines, purchaseports.ReceiptLineRequest{Kind: "material", ItemID: material, POLineNo: 2, ReceivedQty: 300, RatePaise: 200})
	grn = r.PostReceipt(t, req, "pending")
	batch, _, _ = r.BatchOf(t, grn)
	return grn, order, material, batch
}

func cancelReceipt(t *testing.T, r hosttest.PurchaseRig, grn string) (int, map[string]any) {
	t.Helper()
	return r.Post(t, "/goods-receipts/"+grn+"/cancellations", purchaseports.ReasonRequest{Reason: "entered twice"})
}

func onHandOf(t *testing.T, r hosttest.PurchaseRig, material string) any {
	t.Helper()
	return r.Get(t, "/materials/"+material)["quantity_on_hand"]
}

func TestHTTP_ReceiptCancel_ReversesStockMaterialAndOrder(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	grn, order, material, batch := receivedMixed(t, r)

	if st, out := cancelReceipt(t, r, grn); st != http.StatusOK {
		t.Fatalf("cancel: %d %v", st, out)
	}
	doc := r.WaitStatus(t, "/goods-receipts/"+grn, "cancelled")
	c, _ := doc["cancellation"].(map[string]any)
	if c["reason"] != "entered twice" || c["cancelled_at"] == nil || c["step"] != nil || c["requested_by_name"] == "" {
		t.Fatalf("cancellation %v", c)
	}
	if onHand, _ := r.BatchStock(t, batch); onHand != 0 {
		t.Fatalf("batch on hand %d, want 0", onHand)
	}
	if got := onHandOf(t, r, material); got != float64(0) {
		t.Fatalf("material on hand %v, want 0", got)
	}
	if got := r.Get(t, "/orders/"+order)["state"]; got != "placed" {
		t.Fatalf("order state %v, want placed again", got)
	}
	if items, _ := r.Get(t, "/goods-receipts?status=cancelled")["items"].([]any); len(items) != 1 {
		t.Fatalf("cancelled filter: %v", items)
	}
	// a repeated request changes nothing
	if st, out := cancelReceipt(t, r, grn); st != http.StatusConflict || hosttest.CodeOf(out) != "already_cancelled" {
		t.Fatalf("cancel twice: %d %v", st, out)
	}
	if st, out := r.Post(t, "/goods-receipts/"+grn+"/cancellations/retry", nil); st != http.StatusConflict || hosttest.CodeOf(out) != "not_cancelling" {
		t.Fatalf("retry a cancelled receipt: %d %v", st, out)
	}
}

func TestHTTP_ReceiptCancel_MovedStockRefusesAndPutsTheMaterialBack(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	grn, order, material, batch := receivedMixed(t, r)
	if mv := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batch+"/movements", r.Tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "damaged"}); mv.Status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.Status, mv.Body)
	}

	if st, out := cancelReceipt(t, r, grn); st != http.StatusOK {
		t.Fatalf("cancel: %d %v", st, out)
	}
	var c map[string]any
	hosttest.WaitFor(t, "the cancellation to be refused", func() bool {
		doc := r.Get(t, "/goods-receipts/"+grn)
		c, _ = doc["cancellation"].(map[string]any)
		return doc["status"] == "received"
	})
	if c["failure_code"] != "stock_moved" || c["failure_batch_number"] != "LOT-1" || c["failure_short_qty"] != float64(10) {
		t.Fatalf("cancellation %v, want stock_moved on LOT-1 short 10", c)
	}
	if onHand, _ := r.BatchStock(t, batch); onHand != 60 {
		t.Fatalf("batch on hand %d, want 60 untouched", onHand)
	}
	if got := onHandOf(t, r, material); got != float64(300) {
		t.Fatalf("material on hand %v, want 300 put back", got)
	}
	if got := r.Get(t, "/orders/"+order)["state"]; got != "part_received" {
		t.Fatalf("order state %v, want part_received still", got)
	}
}

func TestHTTP_ReceiptCancel_UsedMaterialAndBilledAreRefused(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	grn, _, material, _ := receivedMixed(t, r)
	if st, out := r.Post(t, "/materials/"+material+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: -1, Reason: "torn"}); st != http.StatusOK {
		t.Fatalf("adjust: %d %v", st, out)
	}
	st, out := cancelReceipt(t, r, grn)
	errs, _ := out["errors"].(map[string]any)
	if st != http.StatusConflict || hosttest.CodeOf(out) != "material_used" || errs["lines[1]"] == nil {
		t.Fatalf("cancel with used material: %d %v, want 409 material_used on lines[1]", st, out)
	}
	if got := r.Get(t, "/goods-receipts/"+grn)["status"]; got != "received" {
		t.Fatalf("status %v, want received", got)
	}

	_, bill := r.BilledBatch(t)
	billed, _ := r.Get(t, "/bills/"+bill)["lines"].([]any)[0].(map[string]any)["grn_id"].(string)
	if st, out := cancelReceipt(t, r, billed); st != http.StatusConflict || hosttest.CodeOf(out) != "receipt_billed" {
		t.Fatalf("cancel a billed receipt: %d %v, want 409 receipt_billed", st, out)
	}
}
