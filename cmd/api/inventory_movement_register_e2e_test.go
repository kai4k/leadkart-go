//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	expiryPkg "github.com/leadkart/leadkart-go/internal/common/expiry"
)

// The movement register (W3 lists plan 5, L10b): the stock movements of the whole company over HTTP.
func TestE2E_MovementRegister(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "movereg").AccessToken
	now := time.Now().UTC()
	expires := expiryPkg.MonthEnd(now.Year()+2, now.Month())
	a := invCreateProduct(t, f, tok, "MOV-A", nil)
	b := invCreateProduct(t, f, tok, "MOV-B", nil)
	batchA := invBatchWithStock(t, f, tok, a, "MOV-1", expires, "inbound", 10)
	batchB := invBatchWithStock(t, f, tok, b, "MOV-2", expires, "inbound", 30)

	get := func(query string) (batches []string, body map[string]any) {
		t.Helper()
		resp := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/movements?"+query, tok, nil)
		if resp.status != http.StatusOK {
			t.Fatalf("GET ?%s: status %d body %s", query, resp.status, resp.body)
		}
		body = invObj(t, resp.body)
		items, _ := body["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m["product_name"] == nil || m["batch_number"] == nil {
				t.Fatalf("row without names: %v", m)
			}
			id, _ := m["batch_id"].(string)
			batches = append(batches, id)
		}
		return batches, body
	}
	want := func(what string, got []string, ids ...string) {
		t.Helper()
		if !slices.Equal(got, ids) {
			t.Fatalf("%s: batches %v, want %v", what, got, ids)
		}
	}

	ids, body := get("page_size=1")
	want("newest", ids, batchB)
	invWant(t, body, "sort", "occurred:desc")
	invWant(t, body, "has_more", true)
	cursor, _ := body["next_cursor"].(string)
	ids, _ = get("page_size=1&cursor=" + cursor)
	want("second page", ids, batchA)

	ids, _ = get("sort=occurred:asc&type=inbound")
	want("oldest inbound", ids, batchA, batchB)
	ids, _ = get("product_id=" + a)
	want("one medicine", ids, batchA)
	ids, _ = get("batch_id=" + batchB)
	want("one batch", ids, batchB)
	ids, _ = get("type=write_off")
	want("no such movement", ids)
	ids, _ = get("occurred_to=2020-01-01")
	want("before the company existed", ids)

	resp := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/movements?sort=occurred:asc&cursor="+cursor, tok, nil)
	if resp.status != http.StatusBadRequest || errorCode(t, resp.body) != "invalid_cursor" {
		t.Fatalf("a cursor of another sort: status %d body %s; want 400 invalid_cursor", resp.status, resp.body)
	}
}
