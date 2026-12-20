//go:build integration

// arch-test:raw-sql-reason — // plants the catalogue the order flow starts from (a priced product, a batch
// with its printed expiry and stock position); the product and stock routes write these one step at a time
// and at rates and dates the flow must fix exactly.
// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end HTTP contract test for the Orders + Dispatch surfaces: drives the
// quote→order fulfillment lifecycle through the REAL ServeMux (authz gates,
// permission grants, JSON wire shapes, error mapping) against testcontainers
// Postgres. The saga subscribers live in cmd/worker, so the in-process leg
// uses the manual invoice route; cross-module event delivery is covered by
// the worker-side subscriber tests.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// ordersSampleItems seeds a product in the token's company (list rate ₹90, MRP ₹100 on its one
// batch, GST 18%) and answers one line of ten units of it: every price on a quotation line comes
// from the product master (approvals, price integrity), so a quote needs a real product.
func ordersSampleItems(t *testing.T, f e2eFixture, tok string) []ordersports.QuotationLineRequest {
	t.Helper()
	return []ordersports.QuotationLineRequest{{ProductID: f.seedPricedProduct(t, tenantOfToken(t, tok), 10000, 9000), Quantity: 10}}
}

// seedPricedProduct inserts a product with the given list rate and one sellable batch printing mrp (the
// quotation's MRP is the lowest among the batches that can ship).
func (f e2eFixture) seedPricedProduct(t *testing.T, tenantID string, mrp, listRate int64) string {
	t.Helper()
	id, batch := uuid.NewString(), uuid.NewString()
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
VALUES ($1, $2, $3, 'Paracetamol 500mg', 'Tablet', '10', '30049099', 1800, $4, now(), now(), gen_random_uuid())`, id, tenantID, "SKU-"+id[:8], listRate); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
       manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
VALUES ($1, $2, $3, $4, current_date - 30, (date_trunc('month', current_date) + interval '13 months' - interval '1 day')::date, 'Acme', 'ML-1', $5, 5000, 1000, now(), now(), gen_random_uuid())`,
			batch, id, tenantID, "LOT-"+batch[:8], mrp)
		return err
	})
	if err != nil {
		t.Fatalf("seed product: %v", err)
	}
	return id
}

// TestE2E_Orders_QuoteToInvoiceLifecycle drives the full operator path:
// quotation create → read → approve(+order) → token receipt → confirm → pack →
// invoice (gapless number) → invoice read → payments list, asserting status
// codes, wire shapes, and the money math at each hop.
func TestE2E_Orders_QuoteToInvoiceLifecycle(t *testing.T) {
	// The invoice number prints the financial year of the business day, so the test runs on a fixed
	// business clock, never the wall clock: 31 March 2025, 19:00 UTC is already 1 April in India, the
	// first day of financial year 2025-26.
	fyStart := time.Date(2025, time.March, 31, 19, 0, 0, 0, time.UTC)
	f := newE2EFixtureOnBusinessClock(t, func() time.Time { return fyStart })
	owner := f.registerAndLogin(t, "ordersflow")
	tok := owner.AccessToken

	// Create quotation.
	resp := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.leadFor(t, tok),
		Items:          ordersSampleItems(t, f, tok),
		Note:           "first quote",
	})
	if resp.status != http.StatusCreated {
		t.Fatalf("create quotation: status %d body %s", resp.status, resp.body)
	}
	var created ordersports.CreateQuotationResponse
	if err := json.Unmarshal(resp.body, &created); err != nil {
		t.Fatalf("create quotation decode: %v", err)
	}

	// Read it back.
	resp = f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+created.QuotationID, tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("get quotation: status %d body %s", resp.status, resp.body)
	}
	var quote ordersports.QuotationDto
	if err := json.Unmarshal(resp.body, &quote); err != nil {
		t.Fatalf("get quotation decode: %v", err)
	}
	if quote.State != "draft" || quote.RevisionNumber != 1 {
		t.Fatalf("quotation state=%s rev=%d want draft rev 1", quote.State, quote.RevisionNumber)
	}

	// Approve → seeds the order.
	resp = f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+created.QuotationID+"/approve", tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("approve: status %d body %s", resp.status, resp.body)
	}
	var approved ordersports.ApproveQuotationResponse
	if err := json.Unmarshal(resp.body, &approved); err != nil {
		t.Fatalf("approve decode: %v", err)
	}
	orderPath := "/api/v1/orders/orders/" + approved.OrderID

	// Order read: quotation_approved with computed totals (90000 + 18% GST).
	var ord ordersports.OrderDto
	mustGet := func(stage string) {
		t.Helper()
		resp = f.authedJSON(t, http.MethodGet, orderPath, tok, nil)
		if resp.status != http.StatusOK {
			t.Fatalf("%s get order: status %d body %s", stage, resp.status, resp.body)
		}
		if err := json.Unmarshal(resp.body, &ord); err != nil {
			t.Fatalf("%s get order decode: %v", stage, err)
		}
	}
	mustGet("post-approve")
	if ord.State != "quotation_approved" || ord.GrandTotalPaise != 106200 {
		t.Fatalf("order state=%s total=%d want quotation_approved 106200", ord.State, ord.GrandTotalPaise)
	}

	// Token: a receipt for the order (payments.record gate); the order takes it by event → token_paid.
	payToken(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/"), 25000)

	// Confirm → pack → manual invoice.
	for _, step := range []string{"/confirm", "/pack"} {
		var body any
		if step == "/pack" {
			body = ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}
			ensureStockHeld(t, f, tok, orderPath)
		}
		resp = f.authedJSON(t, http.MethodPost, orderPath+step, tok, body)
		if resp.status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", step, resp.status, resp.body)
		}
	}
	resp = f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("invoice: status %d body %s", resp.status, resp.body)
	}
	var inv ordersports.InvoiceOrderResponse
	if err := json.Unmarshal(resp.body, &inv); err != nil {
		t.Fatalf("invoice decode: %v", err)
	}
	if inv.NumberDisplay != "INV/25-26/00001" {
		t.Fatalf("invoice number %q want INV/25-26/00001", inv.NumberDisplay)
	}

	// Second invoice attempt → 409 (one per order).
	resp = f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
	if resp.status != http.StatusConflict {
		t.Fatalf("re-invoice: status %d want 409 body %s", resp.status, resp.body)
	}

	// Invoice read mirrors the order totals.
	resp = f.authedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("get invoice: status %d body %s", resp.status, resp.body)
	}
	var invDto ordersports.InvoiceDto
	if err := json.Unmarshal(resp.body, &invDto); err != nil {
		t.Fatalf("get invoice decode: %v", err)
	}
	if invDto.GrandTotalPaise != 106200 || invDto.NumberDisplay != inv.NumberDisplay {
		t.Fatalf("invoice dto total=%d number=%s", invDto.GrandTotalPaise, invDto.NumberDisplay)
	}
	// ...and carries its per-HSN summary: one HSN at 18%, adding up to the invoice's taxable value and tax.
	if len(invDto.TaxLines) != 1 {
		t.Fatalf("invoice tax_lines = %+v want one row", invDto.TaxLines)
	}
	if tl := invDto.TaxLines[0]; tl.HSNCode != "30049099" || tl.GSTRateBps != 1800 || tl.TaxableValuePaise != invDto.SubtotalPaise ||
		tl.TaxAmountPaise != invDto.TaxPaise || tl.CGSTPaise+tl.SGSTPaise+tl.IGSTPaise != tl.TaxAmountPaise {
		t.Fatalf("invoice tax line %+v want 30049099 @1800 taxable %d tax %d", tl, invDto.SubtotalPaise, invDto.TaxPaise)
	}

	// The order's receipts show the token receipt, set against the invoice once its receivable opened; it is no payment.
	orderID := strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")
	waitFor(t, "the token is applied to the invoice", func() bool {
		r := f.authedJSON(t, http.MethodGet, receiptsPath+"?order_id="+orderID, tok, nil)
		var l ordersports.ListReceiptsResponse
		return r.status == http.StatusOK && json.Unmarshal(r.body, &l) == nil && len(l.Items) == 1 && l.Items[0].AmountPaise == 25000 &&
			l.Items[0].Earmark == "applied"
	})
	if n := ordersPaymentCount(t, f, tok, orderPath); n != 0 {
		t.Fatalf("payments = %d, want none (a token is a receipt)", n)
	}

	mustGet("post-invoice")
	if ord.State != "invoiced" || ord.InvoiceID == "" {
		t.Fatalf("order state=%s invoiceID=%q want invoiced + linked", ord.State, ord.InvoiceID)
	}

	// Operator credit note (post-delivery return, BRD §A-014): two strips back,
	// 2 x ₹90 of taxable value on the invoice's line → 201 with a gapless number.
	resp = f.authedJSON(t, http.MethodPost, orderPath+"/credit-notes", tok, creditLine("partial return — 2 strips damaged", 18000))
	if resp.status != http.StatusCreated {
		t.Fatalf("mint credit note: status %d body %s", resp.status, resp.body)
	}
	var cn ordersports.MintCreditNoteResponse
	if err := json.Unmarshal(resp.body, &cn); err != nil {
		t.Fatalf("credit note decode: %v", err)
	}
	if cn.CreditNoteID == "" || cn.NumberDisplay == "" {
		t.Fatalf("credit note response = %+v want id + number", cn)
	}
}

// TestE2E_Orders_CancelAndGuards covers the unhappy paths the lifecycle test
// skips: cancel requires a reason (400), cancel persists reason + terminal
// state (204), out-of-order transitions map to 409, and the whole surface is
// 401 without a bearer token.
//
// Cancel while the order is `dispatching` (409 order_dispatch_in_progress) needs the dispatch saga running, so
// it is proven in TestE2E_DispatchSaga_CancelWhileDispatchingIsRefused (dispatch_saga_e2e_test.go).
func TestE2E_Orders_CancelAndGuards(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "orderscancel")
	tok := owner.AccessToken

	resp := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.leadFor(t, tok), Items: ordersSampleItems(t, f, tok),
	})
	if resp.status != http.StatusCreated {
		t.Fatalf("create quotation: status %d body %s", resp.status, resp.body)
	}
	var created ordersports.CreateQuotationResponse
	if err := json.Unmarshal(resp.body, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	resp = f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+created.QuotationID+"/approve", tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("approve: status %d body %s", resp.status, resp.body)
	}
	var approved ordersports.ApproveQuotationResponse
	if err := json.Unmarshal(resp.body, &approved); err != nil {
		t.Fatalf("decode: %v", err)
	}
	orderPath := "/api/v1/orders/orders/" + approved.OrderID

	// Skipping states → 409 invalid transition (pack from quotation_approved).
	resp = f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{
		CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100,
	})
	if resp.status != http.StatusConflict {
		t.Fatalf("premature pack: status %d want 409 body %s", resp.status, resp.body)
	}

	// Cancel without reason → 400.
	resp = f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{})
	if resp.status != http.StatusBadRequest {
		t.Fatalf("cancel no reason: status %d want 400 body %s", resp.status, resp.body)
	}

	// Cancel with reason → 204 + terminal state persisted.
	resp = f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew"})
	if resp.status != http.StatusOK {
		t.Fatalf("cancel: status %d body %s", resp.status, resp.body)
	}
	resp = f.authedJSON(t, http.MethodGet, orderPath, tok, nil)
	var ord ordersports.OrderDto
	if err := json.Unmarshal(resp.body, &ord); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if ord.State != "cancelled" || ord.CancellationReason != "customer withdrew" {
		t.Fatalf("order state=%s reason=%q want cancelled", ord.State, ord.CancellationReason)
	}

	// Unauthenticated → 401 on read and write.
	resp = f.authedJSON(t, http.MethodGet, orderPath, "", nil)
	if resp.status != http.StatusUnauthorized {
		t.Fatalf("anon get order: status %d want 401", resp.status)
	}
	resp = f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", "", ordersports.CreateQuotationRequest{})
	if resp.status != http.StatusUnauthorized {
		t.Fatalf("anon create quotation: status %d want 401", resp.status)
	}

	// Unknown order → 404.
	resp = f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+uuid.NewString(), tok, nil)
	if resp.status != http.StatusNotFound {
		t.Fatalf("missing order: status %d want 404", resp.status)
	}
}
