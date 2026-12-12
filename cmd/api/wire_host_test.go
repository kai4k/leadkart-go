package main

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
)

// Every module's repositories join one transactor over the one pool the host hands them.
func TestNewHostDeps_OneTransactorOverThePool(t *testing.T) {
	t.Parallel()
	d := newHostDeps(nil, nil, nil, time.Now)
	if d.Tx == nil {
		t.Fatal("newHostDeps built no transactor")
	}
	if d.Now == nil {
		t.Fatal("newHostDeps dropped the clock")
	}
}

// The oversize answer covers every bulk route the modules serve, each kind once (design 2026-12-12
// §4.9: the route table left common; each module's ports declare theirs).
func TestBulkRoutes_EveryModulesRoutesOnce(t *testing.T) {
	t.Parallel()
	kinds := map[bulkimport.Kind]bool{}
	for _, r := range bulkRoutes() {
		if kinds[r.Kind] {
			t.Fatalf("kind %s has two bulk routes", r.Kind)
		}
		kinds[r.Kind] = true
	}
	want := []string{"/api/v1/users/bulk", "/api/v1/purchase/suppliers/bulk", "/api/v1/inventory/products/bulk",
		"/api/v1/inventory/batches/bulk", "/api/v1/orders/customer-accounts/bulk", "/api/v1/orders/opening-bills/bulk"}
	if got := bulkimporthttp.Paths(bulkRoutes()); !slices.Equal(got, want) {
		t.Fatalf("bulk paths = %v, want %v", got, want)
	}
}
