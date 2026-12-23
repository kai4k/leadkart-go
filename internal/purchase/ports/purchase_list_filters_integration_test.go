//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s); the
// polls are bounded by waitFor.

package ports_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// Goods in and bills narrow by status and job work by return due; an unknown status is refused, and goods
// still to be billed are received goods only.
func TestHTTP_PurchaseListFilters(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	grn, bills := r.CreditBills(t, 40, 20)
	if st, out := r.Post(t, "/bills/"+bills[1]+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong invoice"}); st != http.StatusOK {
		t.Fatalf("cancel: %d %v", st, out)
	}

	st, out := r.Post(t, "/materials", purchaseports.MaterialRequest{Name: hosttest.Ptr("Carton 10x10"), Unit: hosttest.Ptr("nos"), GSTRateBps: hosttest.IntPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, out)
	}
	mat, _ := out["id"].(string)
	if st, out = r.Post(t, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 1000, Reason: "opening stock"}); st != http.StatusOK {
		t.Fatalf("opening stock: %d %v", st, out)
	}
	send := func(daysAgo int) string {
		t.Helper()
		st, out := r.Post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: r.SupplierID,
			ChallanDate: hosttest.PurchaseDay().AddDate(0, 0, -daysAgo).Format(time.DateOnly), Purpose: "packing",
			Lines: []purchaseports.ChallanLineRequest{{MaterialID: mat, QtySent: 10, ValuePaise: 1000}}})
		if st != http.StatusCreated {
			t.Fatalf("send job work %d days ago: %d %v", daysAgo, st, out)
		}
		id, _ := out["id"].(string)
		return id
	}
	overdue, soon := send(365), send(335)
	send(334) // due in 31 days: neither

	ids := func(path string) []string {
		t.Helper()
		items, _ := r.Get(t, path)["items"].([]any)
		got := []string{}
		for _, item := range items {
			id, _ := item.(map[string]any)["id"].(string)
			got = append(got, id)
		}
		return got
	}
	for path, want := range map[string][]string{
		"/goods-receipts?status=received":                                     {grn},
		"/goods-receipts?status=pending":                                      {},
		"/goods-receipts?status=cancelled":                                    {},
		"/goods-receipts?status=cancelled&to_bill=true":                       {},
		"/bills?status=live":                                                  {bills[0]},
		"/bills?status=cancelled":                                             {bills[1]},
		"/bills?status=live&supplier_id=" + r.SupplierID:                      {bills[0]},
		"/bills?status=cancelled&supplier_id=" + r.SupplierID:                 {bills[1]},
		"/job-work-challans?return_due=soon":                                  {soon},
		"/job-work-challans?return_due=overdue":                               {overdue},
		"/job-work-challans?return_due=soon&job_worker_id=" + r.SupplierID:    {soon},
		"/job-work-challans?return_due=overdue&job_worker_id=" + r.SupplierID: {overdue},
	} {
		if got := ids(path); !slices.Equal(got, want) {
			t.Errorf("GET %s: %v, want %v", path, got, want)
		}
	}

	for _, path := range []string{"/goods-receipts?status=billed", "/bills?status=paid", "/job-work-challans?return_due=later"} {
		st, out := r.Send(t, http.MethodGet, path, nil)
		if st != http.StatusBadRequest || hosttest.CodeOf(out) != "invalid_filter" {
			t.Errorf("GET %s: %d %v, want 400 invalid_filter", path, st, out)
		}
	}
}
