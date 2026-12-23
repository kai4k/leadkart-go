//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	expiryPkg "github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// TestHTTP_Inventory_ProductStockTotalsAndFilters: the product list and detail
// carry the stock totals and the earliest expiry, and the list filters on them.
func TestHTTP_Inventory_ProductStockTotalsAndFilters(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invstock").AccessToken
	now := time.Now().UTC()
	month := func(plus int) time.Time { return expiryPkg.MonthEnd(now.Year(), now.Month()+time.Month(plus)) }

	// A: 40 units printed two months ahead (still for sale: the default stop is the
	// start of the printed month), 20 fourteen months ahead, 5 in a printed month that
	// is over; reorder level 100.
	a := hosttest.InvCreateProduct(t, f, tok, "STK-A", map[string]any{"product_category": "Cardiac", "reorder_level": 100})
	soon := hosttest.InvBatchWithStock(t, f, tok, a, "A-SOON", month(2), "inbound", 40)
	hosttest.InvBatchWithStock(t, f, tok, a, "A-LATE", month(14), "inbound", 20)
	hosttest.InvBatchWithStock(t, f, tok, a, "A-GONE", month(-1), "adjustment", 5)
	// B: plenty of stock, no reorder level. C: no batches, reorder level 10.
	b := hosttest.InvCreateProduct(t, f, tok, "STK-B", nil)
	hosttest.InvBatchWithStock(t, f, tok, b, "B-1", month(14), "inbound", 500)
	c := hosttest.InvCreateProduct(t, f, tok, "STK-C", map[string]any{"reorder_level": 10})

	// Detail: the five buckets; expired units are on hand but not for sale; the earliest
	// expiry is the soonest SELLABLE batch holding stock.
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+soon, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get batch: status %d body %s", resp.Status, resp.Body)
	}
	soonBatch := hosttest.InvObj(t, resp.Body)
	hosttest.InvWant(t, soonBatch, "quantity_on_hand", 40)
	hosttest.InvWant(t, soonBatch, "quantity_reserved", 0)

	pa := hosttest.InvGetProduct(t, f, tok, a)
	hosttest.InvWant(t, pa, "stock_on_hand", 65)
	hosttest.InvWant(t, pa, "stock_reserved", 0)
	hosttest.InvWant(t, pa, "stock_available", 60)
	hosttest.InvWant(t, pa, "stock_unsellable", 5)
	hosttest.InvWant(t, pa, "stock_quarantined", 0)
	hosttest.InvWant(t, pa, "earliest_expiry", soonBatch["expiry_date"])
	pc := hosttest.InvGetProduct(t, f, tok, c)
	hosttest.InvWant(t, pc, "stock_on_hand", 0)
	hosttest.InvWant(t, pc, "stock_available", 0)
	if v, present := pc["earliest_expiry"]; present {
		t.Fatalf("a product with no stock has earliest_expiry %v, want it absent", v)
	}

	// List: same numbers, one read.
	all := hosttest.InvListProducts(t, f, tok, "")
	hosttest.InvWantIDs(t, "no filter", all, a, b, c)
	hosttest.InvWant(t, all[a], "stock_on_hand", 65)
	hosttest.InvWant(t, all[a], "stock_unsellable", 5)
	hosttest.InvWant(t, all[a], "earliest_expiry", soonBatch["expiry_date"])
	hosttest.InvWant(t, all[b], "stock_available", 500)
	hosttest.InvWant(t, all[c], "reorder_level", 10)

	// Filters.
	hosttest.InvWantIDs(t, "low_stock", hosttest.InvListProducts(t, f, tok, "low_stock=true"), a, c)
	hosttest.InvWantIDs(t, "low_stock=false", hosttest.InvListProducts(t, f, tok, "low_stock=false"), a, b, c)
	hosttest.InvWantIDs(t, "expiring_within_days=70", hosttest.InvListProducts(t, f, tok, "expiring_within_days=70"), a)
	hosttest.InvWantIDs(t, "expiring_within_days=3650", hosttest.InvListProducts(t, f, tok, "expiring_within_days=3650"), a, b)
	hosttest.InvWantIDs(t, "expiring_within_days=0", hosttest.InvListProducts(t, f, tok, "expiring_within_days=0"))
	hosttest.InvWantIDs(t, "category", hosttest.InvListProducts(t, f, tok, "category=cardiac"), a)
	hosttest.InvWantIDs(t, "category + low_stock", hosttest.InvListProducts(t, f, tok, "category=General&low_stock=true"), c)
	hosttest.InvWantIDs(t, "search", hosttest.InvListProducts(t, f, tok, "search=stk-b"), b)

	// A filter the server cannot read is refused by name, never ignored.
	for _, bad := range []struct{ query, field, code string }{
		{"low_stock=maybe", "low_stock", "invalid_type"},
		{"expiring_within_days=soon", "expiring_within_days", "invalid_type"},
		{"expiring_within_days=-1", "expiring_within_days", "too_small"},
		{"expiring_within_days=36501", "expiring_within_days", "too_large"},
		{"category=" + strings.Repeat("c", 65), "category", "too_long"},
	} {
		resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products?"+bad.query, tok, nil)
		if resp.Status != http.StatusBadRequest || hosttest.ErrorCode(t, resp.Body) != "invalid_query" {
			t.Fatalf("?%s: status %d body %s; want 400 invalid_query", bad.query, resp.Status, resp.Body)
		}
		if got := hosttest.InvFieldCodes(t, resp.Body, bad.field); !slices.Equal(got, []string{bad.code}) {
			t.Fatalf("?%s: errors.%s = %v, want [%s]", bad.query, bad.field, got, bad.code)
		}
	}

	// Every batch read carries quantity_reserved.
	for _, path := range []string{"/batches?include_expired=true", "/fefo-batches"} {
		resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+a+path, tok, nil)
		if resp.Status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", path, resp.Status, resp.Body)
		}
		items, _ := hosttest.InvObj(t, resp.Body)["items"].([]any)
		if len(items) == 0 {
			t.Fatalf("%s: no batches", path)
		}
		for _, it := range items {
			m, _ := it.(map[string]any)
			hosttest.InvWant(t, m, "quantity_reserved", 0)
		}
	}

	// Another company sees none of it.
	other := f.RegisterAndLogin(t, "invstockother").AccessToken
	hosttest.InvWantIDs(t, "other company", hosttest.InvListProducts(t, f, other, ""))
	if resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+a, other, nil); resp.Status != http.StatusNotFound {
		t.Fatalf("other company reads product: status %d, want 404", resp.Status)
	}
}
