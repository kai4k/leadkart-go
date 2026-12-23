//go:build integration

package hosttest

import (
	"net/http"
	"slices"
	"testing"
	"time"

	expiryPkg "github.com/leadkart/leadkart-go/internal/common/expiry"
)

// invAddBatch adds a batch expiring on expiry; extra keys are merged into the body.
func InvAddBatch(t *testing.T, f HTTPFixture, tok, productID, number string, expiry time.Time, extra map[string]any) HttpResp {
	t.Helper()
	body := map[string]any{
		"batch_number":      number,
		"manufacture_date":  time.Now().UTC().AddDate(-2, 0, 0).Format(time.RFC3339),
		"expiry_month":      expiryPkg.PrintedMonth(expiry),
		"manufacturer_name": "Acme", "manufacturing_licence_number": "ML-1",
		"mrp_paise": 25000, "purchase_price_paise": 18000,
	}
	for k, v := range extra {
		body[k] = v
	}
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+productID+"/batches", tok, body)
}

// invBatchWithStock adds a batch and moves qty units in with the given movement type.
// invMovementBody is the movement-log body for a stock-adding test move: an adjustment says
// which way it goes (C-6), so these helpers put stock in ("up"); every other type carries none.
func InvMovementBody(moveType string, qty int, reason string) map[string]any {
	body := map[string]any{"type": moveType, "quantity": qty, "reason": reason}
	if moveType == "adjustment" {
		body["direction"] = "up"
	}
	return body
}

func InvBatchWithStock(t *testing.T, f HTTPFixture, tok, productID, number string, expiry time.Time, moveType string, qty int) string {
	t.Helper()
	resp := InvAddBatch(t, f, tok, productID, number, expiry, nil)
	if resp.Status != http.StatusCreated {
		t.Fatalf("add batch %s: status %d body %s", number, resp.Status, resp.Body)
	}
	id, _ := InvObj(t, resp.Body)["batch_id"].(string)
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+id+"/movements", tok, InvMovementBody(moveType, qty, "test stock"))
	if resp.Status != http.StatusCreated {
		t.Fatalf("stock batch %s: status %d body %s", number, resp.Status, resp.Body)
	}
	return id
}

// invListProducts returns the product list for the query string, keyed by id.
func InvListProducts(t *testing.T, f HTTPFixture, tok, query string) map[string]map[string]any {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products?"+query, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list products ?%s: status %d body %s", query, resp.Status, resp.Body)
	}
	items, _ := InvObj(t, resp.Body)["items"].([]any)
	out := make(map[string]map[string]any, len(items))
	for _, it := range items {
		m, _ := it.(map[string]any)
		id, _ := m["id"].(string)
		out[id] = m
	}
	return out
}

// invWantIDs fails unless the listed products are exactly want.
func InvWantIDs(t *testing.T, label string, got map[string]map[string]any, want ...string) {
	t.Helper()
	ids := make([]string, 0, len(got))
	for id := range got {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("%s: products %v, want %v", label, ids, want)
	}
}
