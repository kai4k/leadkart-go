//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

// Bulk deactivate and reactivate (W3 lists plan 5, B6): the selected medicines change, the rest are skipped by
// name, and the same X-Command-Id replays the stored answer.
func TestHTTP_BulkProducts(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	tok := f.RegisterAndLogin(t, "bulkmeds").AccessToken
	a := hosttest.InvCreateProduct(t, f, tok, "BULK-A", nil)
	b := hosttest.InvCreateProduct(t, f, tok, "BULK-B", nil)
	unknown := uuid.NewString()

	send := func(path, cmd string, ids ...string) (hosttest.HttpResp, inventoryports.BulkProductsResponse) {
		t.Helper()
		resp := f.DoWithHeaders(t, http.MethodPost, path, tok, map[string]any{"product_ids": ids},
			map[string]string{"X-Command-Id": cmd})
		if resp.Status != http.StatusOK {
			t.Fatalf("%s = %d %s", path, resp.Status, resp.Body)
		}
		var out inventoryports.BulkProductsResponse
		if err := json.Unmarshal(resp.Body, &out); err != nil {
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
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("replay = %d %s replay=%q", again.Status, again.Body, again.Header.Get("X-Idempotent-Replay"))
	}
	if _, out := send("/api/v1/inventory/products/deactivations", uuid.NewString(), a); out.Changed != 0 || out.Skipped[0].Code != "unchanged" {
		t.Fatalf("an inactive medicine: %+v", out)
	}
	if _, out := send("/api/v1/inventory/products/reactivations", uuid.NewString(), a, b); out.Changed != 2 || len(out.Skipped) != 0 {
		t.Fatalf("reactivate answer %+v", out)
	}
}
