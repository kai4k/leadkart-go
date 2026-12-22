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

// The batch register (W3 lists plan 5, L10a): every batch of the company over HTTP, paged by its own cursor.
func TestE2E_BatchRegister(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "batchreg").AccessToken
	now := time.Now().UTC()
	month := func(plus int) time.Time { return expiryPkg.MonthEnd(now.Year(), now.Month()+time.Month(plus)) }
	a := invCreateProduct(t, f, tok, "REG-A", nil)
	b := invCreateProduct(t, f, tok, "REG-B", nil)
	late := invBatchWithStock(t, f, tok, a, "LATE-1", month(14), "inbound", 10)
	soon := invBatchWithStock(t, f, tok, b, "SOON-1", month(3), "inbound", 30)

	get := func(query string) (ids []string, body map[string]any) {
		t.Helper()
		resp := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches?"+query, tok, nil)
		if resp.status != http.StatusOK {
			t.Fatalf("GET ?%s: status %d body %s", query, resp.status, resp.body)
		}
		body = invObj(t, resp.body)
		items, _ := body["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			id, _ := m["id"].(string)
			ids = append(ids, id)
		}
		return ids, body
	}
	want := func(what string, got []string, ids ...string) {
		t.Helper()
		if !slices.Equal(got, ids) {
			t.Fatalf("%s: ids %v, want %v", what, got, ids)
		}
	}

	ids, body := get("page_size=1")
	want("first page", ids, soon)
	invWant(t, body, "sort", "expiry:asc")
	invWant(t, body, "has_more", true)
	row, _ := body["items"].([]any)[0].(map[string]any)
	if row["product_name"] == "" || row["product_name"] == nil {
		t.Fatalf("row without product_name: %v", row)
	}
	cursor, _ := body["next_cursor"].(string)
	ids, _ = get("page_size=1&cursor=" + cursor)
	want("second page", ids, late)

	ids, _ = get("sort=quantity:desc")
	want("by quantity", ids, soon, late)
	ids, _ = get("product_id=" + a)
	want("one medicine", ids, late)
	ids, _ = get("q=soon")
	want("by number", ids, soon)

	resp := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches?sort=quantity:desc&cursor="+cursor, tok, nil)
	if resp.status != http.StatusBadRequest || errorCode(t, resp.body) != "invalid_cursor" {
		t.Fatalf("a cursor of another sort: status %d body %s; want 400 invalid_cursor", resp.status, resp.body)
	}
}
