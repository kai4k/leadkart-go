//go:build integration

package hosttest

import (
	"net/http"
	"testing"
)

// invBatchCount counts a product's batches, expired ones included.
func InvBatchCount(t *testing.T, f HTTPFixture, tok, productID string) int {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+productID+"/batches?include_expired=true", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list batches: status %d body %s", resp.Status, resp.Body)
	}
	items, _ := InvObj(t, resp.Body)["items"].([]any)
	return len(items)
}

// invBatchState returns a batch's on-hand quantity and its ledger rows.
func InvBatchState(t *testing.T, f HTTPFixture, tok, batchID string) (onHand float64, movements []map[string]any) {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get batch: status %d body %s", resp.Status, resp.Body)
	}
	onHand, _ = InvObj(t, resp.Body)["quantity_on_hand"].(float64)
	resp = f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID+"/movements", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list movements: status %d body %s", resp.Status, resp.Body)
	}
	items, _ := InvObj(t, resp.Body)["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		movements = append(movements, m)
	}
	return onHand, movements
}
