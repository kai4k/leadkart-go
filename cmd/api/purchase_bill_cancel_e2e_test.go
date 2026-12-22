//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s); the
// polls are bounded by waitFor.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// releasedOnRead polls the cancelled bill until the worker has given its quantities back to the receipts.
func (r purchaseRig) releasedOnRead(t *testing.T, bill string) map[string]any {
	t.Helper()
	var doc map[string]any
	waitFor(t, "bill "+bill+" to release its receipts", func() bool {
		doc = r.get(t, "/bills/"+bill)
		c, _ := doc["cancellation"].(map[string]any)
		return c["receipts_released"] == true
	})
	return doc
}

// A cancelled bill stays readable with who, when and why, owes nothing, leaves payables, and its receipt
// quantities and supplier invoice number are free to be billed again once the worker has released them.
func TestE2E_BillCancel_ReceiptsReleasedAndPayablesDrop(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	grn, bills := r.creditBills(t, 40, 20) // 60 accepted units, all billed
	bill := bills[0]

	st, out := r.post(t, "/bills/"+bill+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong invoice"})
	if st != http.StatusOK || out["status"] != "cancelled" || num(out, "outstanding_paise") != 0 {
		t.Fatalf("cancel: %d %v, want 200 cancelled owing nothing", st, out)
	}
	c, _ := out["cancellation"].(map[string]any)
	if c["reason"] != "wrong invoice" || c["cancelled_at"] == nil || c["cancelled_by_name"] == "" {
		t.Fatalf("cancellation %v, want the reason, the time and who", c)
	}

	r.releasedOnRead(t, bill)
	payables, _ := r.get(t, "/payables?supplier_id="+r.supplierID)["items"].([]any)
	if len(payables) != 1 || payables[0].(map[string]any)["id"] != bills[1] {
		t.Fatalf("payables %v, want the live bill alone", payables)
	}
	total := int64(40 * 5250)
	again := purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "CR/1", BillDate: purchaseToday(), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}}
	if st, out = r.post(t, "/bills", again); st != http.StatusCreated {
		t.Fatalf("bill the released quantity under the same invoice number: %d %v, want 201", st, out)
	}
}

func TestE2E_BillCancel_Refusals(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	_, bills := r.creditBills(t, 20, 20)
	paid, free := bills[0], bills[1]
	r.pay(t, 1000, toBill(paid, 1000))
	reason := purchaseports.ReasonRequest{Reason: "wrong invoice"}

	if st, out := r.post(t, "/bills/"+paid+"/cancellations", reason); st != http.StatusConflict || codeOf(out) != "bill_has_settlements" {
		t.Fatalf("cancel a part-paid bill: %d %v, want 409 bill_has_settlements", st, out)
	}
	if st, out := r.post(t, "/bills/"+free+"/cancellations", purchaseports.ReasonRequest{}); st != http.StatusUnprocessableEntity {
		t.Fatalf("cancel with no reason: %d %v, want 422", st, out)
	}
	if st, out := r.post(t, "/bills/"+uuid.NewString()+"/cancellations", reason); st != http.StatusNotFound {
		t.Fatalf("cancel an unknown bill: %d %v, want 404", st, out)
	}
	if st, out := r.post(t, "/bills/"+free+"/cancellations", reason); st != http.StatusOK {
		t.Fatalf("cancel: %d %v", st, out)
	}
	if st, out := r.post(t, "/bills/"+free+"/cancellations", reason); st != http.StatusConflict || codeOf(out) != "already_cancelled" {
		t.Fatalf("cancel twice: %d %v, want 409 already_cancelled", st, out)
	}
}

// The cancel retried under its X-Command-Id answers its first answer again and writes once.
func TestE2E_BillCancel_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return crmapp.Application{}, wireOrders(depsOf(pool, nil)), []serverOption{withPurchase(wirePurchase(depsOf(pool, time.Now)))}
	})
	r := purchaseRigOn(t, f)
	_, bills := r.creditBills(t, 20)
	cmd := map[string]string{"X-Command-Id": uuid.NewString()}
	path := purchaseBase + "/bills/" + bills[0] + "/cancellations"
	body := purchaseports.ReasonRequest{Reason: "wrong invoice"}
	first := r.f.doWithHeaders(t, http.MethodPost, path, r.tok, body, cmd)
	r.f.wantStatus(t, "cancel", first, http.StatusOK)
	again := r.f.doWithHeaders(t, http.MethodPost, path, r.tok, body, cmd)
	r.f.wantStatus(t, "cancel retried", again, http.StatusOK)
	if again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("retried: replay=%q body %s, want the first answer replayed", again.header.Get("X-Idempotent-Replay"), again.body)
	}
}
