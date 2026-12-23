//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s); the
// polls are bounded by waitFor.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// A cancelled bill stays readable with who, when and why, owes nothing, leaves payables, and its receipt
// quantities and supplier invoice number are free to be billed again once the worker has released them.
func TestHTTP_BillCancel_ReceiptsReleasedAndPayablesDrop(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	grn, bills := r.CreditBills(t, 40, 20) // 60 accepted units, all billed
	bill := bills[0]

	st, out := r.Post(t, "/bills/"+bill+"/cancellations", purchaseports.ReasonRequest{Reason: "wrong invoice"})
	if st != http.StatusOK || out["status"] != "cancelled" || hosttest.Num(out, "outstanding_paise") != 0 {
		t.Fatalf("cancel: %d %v, want 200 cancelled owing nothing", st, out)
	}
	c, _ := out["cancellation"].(map[string]any)
	if c["reason"] != "wrong invoice" || c["cancelled_at"] == nil || c["cancelled_by_name"] == "" {
		t.Fatalf("cancellation %v, want the reason, the time and who", c)
	}

	r.ReleasedOnRead(t, bill)
	payables, _ := r.Get(t, "/payables?supplier_id="+r.SupplierID)["items"].([]any)
	if len(payables) != 1 || payables[0].(map[string]any)["id"] != bills[1] {
		t.Fatalf("payables %v, want the live bill alone", payables)
	}
	total := int64(40 * 5250)
	again := purchaseports.BillRequest{SupplierID: r.SupplierID, InvoiceNo: "CR/1", BillDate: hosttest.PurchaseToday(), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}}
	if st, out = r.Post(t, "/bills", again); st != http.StatusCreated {
		t.Fatalf("bill the released quantity under the same invoice number: %d %v, want 201", st, out)
	}
}

func TestHTTP_BillCancel_Refusals(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, bills := r.CreditBills(t, 20, 20)
	paid, free := bills[0], bills[1]
	r.Pay(t, 1000, hosttest.ToBill(paid, 1000))
	reason := purchaseports.ReasonRequest{Reason: "wrong invoice"}

	if st, out := r.Post(t, "/bills/"+paid+"/cancellations", reason); st != http.StatusConflict || hosttest.CodeOf(out) != "bill_has_settlements" {
		t.Fatalf("cancel a part-paid bill: %d %v, want 409 bill_has_settlements", st, out)
	}
	if st, out := r.Post(t, "/bills/"+free+"/cancellations", purchaseports.ReasonRequest{}); st != http.StatusUnprocessableEntity {
		t.Fatalf("cancel with no reason: %d %v, want 422", st, out)
	}
	if st, out := r.Post(t, "/bills/"+uuid.NewString()+"/cancellations", reason); st != http.StatusNotFound {
		t.Fatalf("cancel an unknown bill: %d %v, want 404", st, out)
	}
	if st, out := r.Post(t, "/bills/"+free+"/cancellations", reason); st != http.StatusOK {
		t.Fatalf("cancel: %d %v", st, out)
	}
	if st, out := r.Post(t, "/bills/"+free+"/cancellations", reason); st != http.StatusConflict || hosttest.CodeOf(out) != "already_cancelled" {
		t.Fatalf("cancel twice: %d %v, want 409 already_cancelled", st, out)
	}
}

// The cancel retried under its X-Command-Id answers its first answer again and writes once.
func TestHTTP_BillCancel_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return crmapp.Application{}, host.WireOrders(hosttest.DepsOf(pool, nil)), []host.ServerOption{host.WithPurchase(host.WirePurchase(hosttest.DepsOf(pool, time.Now)))}
	})
	r := hosttest.PurchaseRigOn(t, f)
	_, bills := r.CreditBills(t, 20)
	cmd := map[string]string{"X-Command-Id": uuid.NewString()}
	path := hosttest.PurchaseBase + "/bills/" + bills[0] + "/cancellations"
	body := purchaseports.ReasonRequest{Reason: "wrong invoice"}
	first := r.F.DoWithHeaders(t, http.MethodPost, path, r.Tok, body, cmd)
	r.F.WantStatus(t, "cancel", first, http.StatusOK)
	again := r.F.DoWithHeaders(t, http.MethodPost, path, r.Tok, body, cmd)
	r.F.WantStatus(t, "cancel retried", again, http.StatusOK)
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("retried: replay=%q body %s, want the first answer replayed", again.Header.Get("X-Idempotent-Replay"), again.Body)
	}
}
