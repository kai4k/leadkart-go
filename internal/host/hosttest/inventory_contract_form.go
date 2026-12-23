//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
)

// invObj decodes a JSON object body.
func InvObj(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return m
}

// invFieldCodes returns the rule codes of one field in an error body.
func InvFieldCodes(t *testing.T, body []byte, field string) []string {
	t.Helper()
	var e struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	return e.Errors[field]
}

// invProductBody is a valid create body with the given SKU; extra keys are merged in.
func InvProductBody(sku string, extra map[string]any) map[string]any {
	b := map[string]any{
		"sku": sku, "name": "Product " + sku, "dosage_form": "tablet", "pack_size": "10x10", "hsn_code": "30049099",
	}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

// invCreateProduct creates a product and returns its id.
func InvCreateProduct(t *testing.T, f HTTPFixture, tok, sku string, extra map[string]any) string {
	t.Helper()
	body := InvProductBody(sku, extra)
	if _, given := body["gst_rate_id"]; !given {
		body["gst_rate_id"] = HTTPRate(t, f, tok, 1800) // the form always names a rate of the company list
	}
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, body)
	if resp.Status != http.StatusCreated {
		t.Fatalf("create product %s: status %d body %s", sku, resp.Status, resp.Body)
	}
	id, _ := InvObj(t, resp.Body)["product_id"].(string)
	if id == "" {
		t.Fatalf("create product %s: no product_id in %s", sku, resp.Body)
	}
	return id
}

// invGetProduct reads one product.
func InvGetProduct(t *testing.T, f HTTPFixture, tok, id string) map[string]any {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+id, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get product: status %d body %s", resp.Status, resp.Body)
	}
	return InvObj(t, resp.Body)
}

// invWant fails unless got[key] equals want (numbers compare as float64).
func InvWant(t *testing.T, got map[string]any, key string, want any) {
	t.Helper()
	if n, ok := want.(int); ok {
		want = float64(n)
	}
	if got[key] != want {
		t.Fatalf("%s = %v (%T), want %v; whole body: %v", key, got[key], got[key], want, got)
	}
}
