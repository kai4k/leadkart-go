//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// C-5, C-6 and C-7 end to end: the ledger of a whole product, an adjustment that says which way it goes,
// and the list of the medicines that hold stock back.

package main

import (
	"net/http"
	"testing"
	"time"
)

func TestE2E_Inventory_ProductLedgerAdjustmentDirectionAndHeldBack(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "invledger").AccessToken
	p := invCreateProduct(t, f, tok, "LED-1", nil)
	other := invCreateProduct(t, f, tok, "LED-2", nil)
	live := time.Now().UTC().AddDate(1, 0, 0)
	lotA := invBatchWithStock(t, f, tok, p, "LOT-A", live, "inbound", 100)
	lotB := invBatchWithStock(t, f, tok, p, "LOT-B", live, "inbound", 40)
	invBatchWithStock(t, f, tok, other, "LOT-X", live, "inbound", 7)

	move := func(batch string, body map[string]any) httpResp {
		t.Helper()
		return f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batch+"/movements", tok, body)
	}

	// C-6: an adjustment needs a direction; up adds, down takes away, the DTO says which
	for name, body := range map[string]map[string]any{
		"no direction":            {"type": "adjustment", "quantity": 5, "reason": "count"},
		"unknown direction":       {"type": "adjustment", "quantity": 5, "direction": "sideways", "reason": "count"},
		"direction on a stock-in": {"type": "inbound", "quantity": 5, "direction": "up", "reason": "count"},
	} {
		want := map[string]string{"no direction": "direction_required", "unknown direction": "invalid_direction", "direction on a stock-in": "direction_not_allowed"}[name]
		if r := move(lotA, body); r.status != http.StatusUnprocessableEntity || errorCode(t, r.body) != want {
			t.Errorf("%s: %d %s, want 422 %s", name, r.status, r.body, want)
		}
	}
	if r := move(lotA, map[string]any{"type": "adjustment", "quantity": 10, "direction": "down", "reason": "shrinkage"}); r.status != http.StatusCreated {
		t.Fatalf("adjust down: %d %s", r.status, r.body)
	}
	if r := move(lotB, map[string]any{"type": "adjustment", "quantity": 3, "direction": "up", "reason": "found"}); r.status != http.StatusCreated {
		t.Fatalf("adjust up: %d %s", r.status, r.body)
	}
	if onHand, _ := invBatchState(t, f, tok, lotA); onHand != 90 {
		t.Errorf("lot A on hand %v after a count down of 10, want 90", onHand)
	}
	if onHand, _ := invBatchState(t, f, tok, lotB); onHand != 43 {
		t.Errorf("lot B on hand %v after a count up of 3, want 43", onHand)
	}
	if r := move(lotA, map[string]any{"type": "adjustment", "quantity": 1000, "direction": "down", "reason": "too much"}); r.status != http.StatusConflict || errorCode(t, r.body) != "insufficient_stock" {
		t.Errorf("adjust down past what is held: %d %s, want 409 insufficient_stock", r.status, r.body)
	}

	// C-5: one ledger for the product, newest first, naming each row's batch; the other product's rows stay out
	r := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+p+"/movements", tok, nil)
	if r.status != http.StatusOK {
		t.Fatalf("product ledger: %d %s", r.status, r.body)
	}
	items, _ := invObj(t, r.body)["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("product ledger has %d rows, want 4 (two stock-ins and two adjustments)", len(items))
	}
	first, _ := items[0].(map[string]any)
	invWant(t, first, "type", "adjustment")
	invWant(t, first, "direction", "up")
	invWant(t, first, "batch_number", "LOT-B")
	second, _ := items[1].(map[string]any)
	invWant(t, second, "direction", "down")
	invWant(t, second, "batch_number", "LOT-A")
	page := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+p+"/movements?page_size=3", tok, nil).body)
	if got, _ := page["items"].([]any); len(got) != 3 || page["has_more"] != true || page["next_cursor"] == "" {
		t.Errorf("page_size=3: %v, want 3 rows and a next cursor", page)
	}
	only := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+p+"/movements?type=adjustment", tok, nil).body)
	if got, _ := only["items"].([]any); len(got) != 2 {
		t.Errorf("type=adjustment: %d rows, want 2", len(got))
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+p+"/movements?type=teleport", tok, nil); r.status != http.StatusBadRequest {
		t.Errorf("type=teleport: %d %s, want 400", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products/00000000-0000-7000-8000-000000000001/movements", tok, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "product_not_found" {
		t.Errorf("unknown product: %d %s, want 404 product_not_found", r.status, r.body)
	}

	// C-7: only the product with units set apart is "held back"
	if r := move(lotA, map[string]any{"type": "quarantine", "quantity": 5, "reason": "QC hold"}); r.status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", r.status, r.body)
	}
	invWantIDs(t, "quarantined=true", invListProducts(t, f, tok, "quarantined=true"), p)
	invWantIDs(t, "quarantined=false", invListProducts(t, f, tok, "quarantined=false"), p, other)
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products?quarantined=maybe", tok, nil); r.status != http.StatusBadRequest {
		t.Errorf("quarantined=maybe: %d %s, want 400 invalid_query", r.status, r.body)
	} else if got := invFieldCodes(t, r.body, "quarantined"); len(got) != 1 || got[0] != "invalid_type" {
		t.Errorf("quarantined=maybe: errors.quarantined = %v, want [invalid_type]", got)
	}
}
