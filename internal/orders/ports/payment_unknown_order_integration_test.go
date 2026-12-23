//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestHTTP_Orders_PaymentForUnknownOrderIs404: a payment needs an order the
// caller can see. the handler refuses an unknown id (or another company's
// order) with 404, and orders.payments has a tenant-scoped foreign key to
// orders.orders behind it, so no payment row can belong to no order.
func TestHTTP_Orders_PaymentForUnknownOrderIs404(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "payunknown").AccessToken
	otherTok := f.RegisterAndLogin(t, "payother").AccessToken
	body := ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 100}

	unknown := "/api/v1/orders/orders/" + uuid.NewString()
	resp := f.AuthedJSON(t, http.MethodPost, unknown+"/payments", tok, body)
	if resp.Status != http.StatusNotFound || hosttest.ErrorCode(t, resp.Body) != "order_not_found" {
		t.Fatalf("unknown order: status %d body %s; want 404 order_not_found", resp.Status, resp.Body)
	}
	if n := hosttest.OrdersPaymentCount(t, f, tok, unknown); n != 0 {
		t.Fatalf("payments written for an unknown order = %d, want 0", n)
	}

	// Another company's order is as unknown as a random id.
	foreign := hosttest.OrdersApprovedOrder(t, f, otherTok)
	resp = f.AuthedJSON(t, http.MethodPost, foreign+"/payments", tok, body)
	if resp.Status != http.StatusNotFound || hosttest.ErrorCode(t, resp.Body) != "order_not_found" {
		t.Fatalf("another company's order: status %d body %s; want 404 order_not_found", resp.Status, resp.Body)
	}
	if n := hosttest.OrdersPaymentCount(t, f, otherTok, foreign); n != 0 {
		t.Fatalf("payments on the other company's order = %d, want 0", n)
	}
	if n := hosttest.OrdersPaymentCount(t, f, tok, foreign); n != 0 {
		t.Fatalf("payments the caller wrote against the other company's order = %d, want 0", n)
	}

	// A real order of the caller, paid by a cleared cheque, still records its refund, as before.
	own := hosttest.OrdersApprovedOrder(t, f, tok)
	hosttest.ClearedChequeOn(t, f, tok, hosttest.ReadOrder(t, f, tok, strings.TrimPrefix(own, "/api/v1/orders/orders/")).CustomerLeadID,
		strings.TrimPrefix(own, "/api/v1/orders/orders/"), 100)
	resp = f.AuthedJSON(t, http.MethodPost, own+"/payments", tok, body)
	if resp.Status != http.StatusCreated {
		t.Fatalf("own order: status %d body %s; want 201", resp.Status, resp.Body)
	}
	if n := hosttest.OrdersPaymentCount(t, f, tok, own); n != 2 {
		t.Fatalf("payments on the caller's order = %d, want 2 (the cheque's line and the refund)", n)
	}
}
