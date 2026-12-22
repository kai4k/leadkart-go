//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestE2E_Orders_PaymentForUnknownOrderIs404: a payment needs an order the
// caller can see. the handler refuses an unknown id (or another company's
// order) with 404, and orders.payments has a tenant-scoped foreign key to
// orders.orders behind it, so no payment row can belong to no order.
func TestE2E_Orders_PaymentForUnknownOrderIs404(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "payunknown").AccessToken
	otherTok := f.registerAndLogin(t, "payother").AccessToken
	body := ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 100}

	unknown := "/api/v1/orders/orders/" + uuid.NewString()
	resp := f.authedJSON(t, http.MethodPost, unknown+"/payments", tok, body)
	if resp.status != http.StatusNotFound || errorCode(t, resp.body) != "order_not_found" {
		t.Fatalf("unknown order: status %d body %s; want 404 order_not_found", resp.status, resp.body)
	}
	if n := ordersPaymentCount(t, f, tok, unknown); n != 0 {
		t.Fatalf("payments written for an unknown order = %d, want 0", n)
	}

	// Another company's order is as unknown as a random id.
	foreign := ordersApprovedOrder(t, f, otherTok)
	resp = f.authedJSON(t, http.MethodPost, foreign+"/payments", tok, body)
	if resp.status != http.StatusNotFound || errorCode(t, resp.body) != "order_not_found" {
		t.Fatalf("another company's order: status %d body %s; want 404 order_not_found", resp.status, resp.body)
	}
	if n := ordersPaymentCount(t, f, otherTok, foreign); n != 0 {
		t.Fatalf("payments on the other company's order = %d, want 0", n)
	}
	if n := ordersPaymentCount(t, f, tok, foreign); n != 0 {
		t.Fatalf("payments the caller wrote against the other company's order = %d, want 0", n)
	}

	// A real order of the caller, paid by a cleared cheque, still records its refund, as before.
	own := ordersApprovedOrder(t, f, tok)
	clearedChequeOn(t, f, tok, readOrder(t, f, tok, strings.TrimPrefix(own, "/api/v1/orders/orders/")).CustomerLeadID,
		strings.TrimPrefix(own, "/api/v1/orders/orders/"), 100)
	resp = f.authedJSON(t, http.MethodPost, own+"/payments", tok, body)
	if resp.status != http.StatusCreated {
		t.Fatalf("own order: status %d body %s; want 201", resp.status, resp.body)
	}
	if n := ordersPaymentCount(t, f, tok, own); n != 2 {
		t.Fatalf("payments on the caller's order = %d, want 2 (the cheque's line and the refund)", n)
	}
}
