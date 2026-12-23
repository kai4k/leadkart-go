//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end tests for the inventory contract the rebuilt web screens need:
// what the product form sends and reads back, and the server-supplied category
// list. Bodies are plain maps, so a test states the wire names it expects.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// TestHTTP_Inventory_ProductFormFields: category, reorder level and the
// expiry-alert threshold can be sent on create and update and are read back.
func TestHTTP_Inventory_ProductFormFields(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invform").AccessToken

	// Sent on create, read back; the category never decides the GST rate.
	id := hosttest.InvCreateProduct(t, f, tok, "FORM-1", map[string]any{
		"product_category": "Nutraceuticals", "reorder_level": 50, "expiry_alert_threshold_days": 30,
	})
	p := hosttest.InvGetProduct(t, f, tok, id)
	hosttest.InvWant(t, p, "product_category", "Nutraceuticals")
	hosttest.InvWant(t, p, "reorder_level", 50)
	hosttest.InvWant(t, p, "expiry_alert_threshold_days", 30)
	hosttest.InvWant(t, p, "gst_rate_bps", 1800)

	// Left out: the documented defaults.
	p = hosttest.InvGetProduct(t, f, tok, hosttest.InvCreateProduct(t, f, tok, "FORM-2", nil))
	hosttest.InvWant(t, p, "product_category", "General")
	hosttest.InvWant(t, p, "reorder_level", 0)
	hosttest.InvWant(t, p, "expiry_alert_threshold_days", 90)

	// An explicit 0 switches the expiry alert off; it is not replaced by 90.
	p = hosttest.InvGetProduct(t, f, tok, hosttest.InvCreateProduct(t, f, tok, "FORM-3", map[string]any{"expiry_alert_threshold_days": 0}))
	hosttest.InvWant(t, p, "expiry_alert_threshold_days", 0)

	// Update.
	path := "/api/v1/inventory/products/" + id
	resp := f.AuthedJSON(t, http.MethodPatch, path, tok, map[string]any{
		"product_category": "Diabetic", "reorder_level": 7, "expiry_alert_threshold_days": 45,
	})
	if resp.Status != http.StatusOK {
		t.Fatalf("patch: status %d body %s", resp.Status, resp.Body)
	}
	p = hosttest.InvGetProduct(t, f, tok, id)
	hosttest.InvWant(t, p, "product_category", "Diabetic")
	hosttest.InvWant(t, p, "reorder_level", 7)
	hosttest.InvWant(t, p, "expiry_alert_threshold_days", 45)
	hosttest.InvWant(t, p, "gst_rate_bps", 1800) // a category change never rewrites the rate

	// Refusals name the field.
	long := strings.Repeat("c", 65)
	bad := []struct {
		name  string
		extra map[string]any
		field string
		code  string
	}{
		{"negative reorder level", map[string]any{"reorder_level": -1}, "reorder_level", "too_small"},
		{"reorder level over the column", map[string]any{"reorder_level": 2147483648}, "reorder_level", "too_large"},
		{"negative threshold", map[string]any{"expiry_alert_threshold_days": -1}, "expiry_alert_threshold_days", "too_small"},
		{"threshold over the limit", map[string]any{"expiry_alert_threshold_days": 36501}, "expiry_alert_threshold_days", "too_large"},
		{"category over 64 characters", map[string]any{"product_category": long}, "product_category", "too_long"},
		{"category with NUL", map[string]any{"product_category": "a\x00b"}, "product_category", "invalid_characters"},
	}
	for i, c := range bad {
		sku := "BAD-" + string(rune('A'+i))
		for _, call := range []struct {
			method, path string
			body         map[string]any
		}{
			{http.MethodPost, "/api/v1/inventory/products", hosttest.InvProductBody(sku, c.extra)},
			{http.MethodPatch, path, c.extra},
		} {
			resp := f.AuthedJSON(t, call.method, call.path, tok, call.body)
			if resp.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, resp.Body) != "validation_failed" {
				t.Fatalf("%s (%s): status %d body %s; want 422 validation_failed", c.name, call.method, resp.Status, resp.Body)
			}
			if got := hosttest.InvFieldCodes(t, resp.Body, c.field); !slices.Equal(got, []string{c.code}) {
				t.Fatalf("%s (%s): errors.%s = %v, want [%s]; body %s", c.name, call.method, c.field, got, c.code, resp.Body)
			}
		}
	}
	// A refused update changed nothing.
	p = hosttest.InvGetProduct(t, f, tok, id)
	hosttest.InvWant(t, p, "reorder_level", 7)
	hosttest.InvWant(t, p, "product_category", "Diabetic")
}

// TestHTTP_Inventory_ProductCategories: the form reads the categories from the
// server (the seeded reference table). A category carries no GST rate: the rate
// comes from the company own list.
func TestHTTP_Inventory_ProductCategories(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invcat").AccessToken

	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/product-categories", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("status %d body %s; want 200", resp.Status, resp.Body)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []string{"Ayurvedic", "Cardiac", "Diabetic", "General", "Gynaecology", "Nephrology", "Nutraceuticals", "Ortho", "Paediatrics"}
	names := make([]string, 0, len(out.Items))
	for _, it := range out.Items {
		names = append(names, it["category"].(string))
		if _, has := it["default_gst_rate_bps"]; has {
			t.Fatalf("a category must carry no GST rate (no default rate): %v", it)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("categories %v, want %v in name order", names, want)
	}

	// Without a token the list is not served.
	if resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/product-categories", "", nil); resp.Status != http.StatusUnauthorized {
		t.Fatalf("no token: status %d, want 401", resp.Status)
	}
}
