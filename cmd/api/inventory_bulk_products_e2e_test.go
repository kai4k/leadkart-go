//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

// Bulk deactivate and reactivate (W3 lists plan 5, B6): the selected medicines change, the rest are skipped by
// name, and the same X-Command-Id replays the stored answer.
func TestE2E_BulkProducts(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil)
	tok := f.registerAndLogin(t, "bulkmeds").AccessToken
	a := invCreateProduct(t, f, tok, "BULK-A", nil)
	b := invCreateProduct(t, f, tok, "BULK-B", nil)
	unknown := uuid.NewString()

	send := func(path, cmd string, ids ...string) (httpResp, inventoryports.BulkProductsResponse) {
		t.Helper()
		resp := f.doWithHeaders(t, http.MethodPost, path, tok, map[string]any{"product_ids": ids},
			map[string]string{"X-Command-Id": cmd})
		if resp.status != http.StatusOK {
			t.Fatalf("%s = %d %s", path, resp.status, resp.body)
		}
		var out inventoryports.BulkProductsResponse
		if err := json.Unmarshal(resp.body, &out); err != nil {
			t.Fatal(err)
		}
		return resp, out
	}

	cmd := uuid.NewString()
	first, out := send("/api/v1/inventory/products/deactivations", cmd, a, b, unknown)
	if out.Changed != 2 || len(out.Skipped) != 1 || out.Skipped[0].ProductID != unknown || out.Skipped[0].Code != "product_not_found" {
		t.Fatalf("deactivate answer %+v", out)
	}
	again, _ := send("/api/v1/inventory/products/deactivations", cmd, a, b, unknown)
	if again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("replay = %d %s replay=%q", again.status, again.body, again.header.Get("X-Idempotent-Replay"))
	}
	if _, out := send("/api/v1/inventory/products/deactivations", uuid.NewString(), a); out.Changed != 0 || out.Skipped[0].Code != "unchanged" {
		t.Fatalf("an inactive medicine: %+v", out)
	}
	if _, out := send("/api/v1/inventory/products/reactivations", uuid.NewString(), a, b); out.Changed != 2 || len(out.Skipped) != 0 {
		t.Fatalf("reactivate answer %+v", out)
	}
}
