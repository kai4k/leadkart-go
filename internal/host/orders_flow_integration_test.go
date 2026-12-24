//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end HTTP contract test for the Orders + Dispatch surfaces: drives the
// quote→order fulfillment lifecycle through the REAL ServeMux (authz gates,
// permission grants, JSON wire shapes, error mapping) against testcontainers
// Postgres. The saga subscribers live in cmd/worker, so the in-process leg
// uses the manual invoice route; cross-module event delivery is covered by
// the worker-side subscriber tests.

package host_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestHTTP_Orders_QuoteToInvoiceLifecycle drives the full operator path:
// quotation create → read → approve(+order) → token receipt → confirm → pack →
// invoice (gapless number) → invoice read → payments list, asserting status
// codes, wire shapes, and the money math at each hop.
func TestHTTP_Orders_QuoteToInvoiceLifecycle(t *testing.T) {
	t.Parallel()
	// The invoice number prints the financial year of the business day, so the test runs on a fixed
	// business clock, never the wall clock: 31 March 2025, 19:00 UTC is already 1 April in India, the
	// first day of financial year 2025-26.
	fyStart := time.Date(2025, time.March, 31, 19, 0, 0, 0, time.UTC)
	f := hosttest.NewHTTPFixtureOnBusinessClock(t, func() time.Time { return fyStart })
	owner := f.RegisterAndLogin(t, "ordersflow")
	tok := owner.AccessToken

	// Create quotation.
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, tok),
		Items:          hosttest.OrdersSampleItems(t, f, tok),
		Note:           "first quote",
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create quotation: status %d body %s", resp.Status, resp.Body)
	}
	var created ordersports.CreateQuotationResponse
	if err := json.Unmarshal(resp.Body, &created); err != nil {
		t.Fatalf("create quotation decode: %v", err)
	}

	// Read it back.
	resp = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+created.QuotationID, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get quotation: status %d body %s", resp.Status, resp.Body)
	}
	var quote ordersports.QuotationDto
	if err := json.Unmarshal(resp.Body, &quote); err != nil {
		t.Fatalf("get quotation decode: %v", err)
	}
	if quote.State != "draft" || quote.RevisionNumber != 1 {
		t.Fatalf("quotation state=%s rev=%d want draft rev 1", quote.State, quote.RevisionNumber)
	}

	// Approve → seeds the order.
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+created.QuotationID+"/approve", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("approve: status %d body %s", resp.Status, resp.Body)
	}
	var approved ordersports.ApproveQuotationResponse
	if err := json.Unmarshal(resp.Body, &approved); err != nil {
		t.Fatalf("approve decode: %v", err)
	}
	orderPath := "/api/v1/orders/orders/" + approved.OrderID

	// Order read: quotation_approved with computed totals (90000 + 18% GST).
	var ord ordersports.OrderDto
	mustGet := func(stage string) {
		t.Helper()
		resp = f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil)
		if resp.Status != http.StatusOK {
			t.Fatalf("%s get order: status %d body %s", stage, resp.Status, resp.Body)
		}
		if err := json.Unmarshal(resp.Body, &ord); err != nil {
			t.Fatalf("%s get order decode: %v", stage, err)
		}
	}
	mustGet("post-approve")
	if ord.State != "quotation_approved" || ord.GrandTotalPaise != 106200 {
		t.Fatalf("order state=%s total=%d want quotation_approved 106200", ord.State, ord.GrandTotalPaise)
	}

	// Token: a receipt for the order (payments.record gate); the order takes it by event → token_paid.
	hosttest.PayToken(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/"), 25000)

	// Confirm → pack → manual invoice.
	for _, step := range []string{"/confirm", "/pack"} {
		var body any
		if step == "/pack" {
			body = ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}
			hosttest.EnsureStockHeld(t, f, tok, orderPath)
		}
		resp = f.AuthedJSON(t, http.MethodPost, orderPath+step, tok, body)
		if resp.Status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", step, resp.Status, resp.Body)
		}
	}
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("invoice: status %d body %s", resp.Status, resp.Body)
	}
	var inv ordersports.InvoiceOrderResponse
	if err := json.Unmarshal(resp.Body, &inv); err != nil {
		t.Fatalf("invoice decode: %v", err)
	}
	if inv.NumberDisplay != "INV/25-26/00001" {
		t.Fatalf("invoice number %q want INV/25-26/00001", inv.NumberDisplay)
	}

	// Second invoice attempt → 409 (one per order).
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
	if resp.Status != http.StatusConflict {
		t.Fatalf("re-invoice: status %d want 409 body %s", resp.Status, resp.Body)
	}

	// Invoice read mirrors the order totals.
	resp = f.AuthedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get invoice: status %d body %s", resp.Status, resp.Body)
	}
	var invDto ordersports.InvoiceDto
	if err := json.Unmarshal(resp.Body, &invDto); err != nil {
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
	hosttest.WaitFor(t, "the token is applied to the invoice", func() bool {
		r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?order_id="+orderID, tok, nil)
		var l ordersports.ListReceiptsResponse
		return r.Status == http.StatusOK && json.Unmarshal(r.Body, &l) == nil && len(l.Items) == 1 && l.Items[0].AmountPaise == 25000 &&
			l.Items[0].Earmark == "applied"
	})
	if n := hosttest.OrdersPaymentCount(t, f, tok, orderPath); n != 0 {
		t.Fatalf("payments = %d, want none (a token is a receipt)", n)
	}

	mustGet("post-invoice")
	if ord.State != "invoiced" || ord.InvoiceID == "" {
		t.Fatalf("order state=%s invoiceID=%q want invoiced + linked", ord.State, ord.InvoiceID)
	}

	// Operator credit note (post-delivery return, BRD §A-014): two strips back,
	// 2 x ₹90 of taxable value on the invoice's line → 201 with a gapless number.
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/credit-notes", tok, hosttest.CreditLine("partial return — 2 strips damaged", 18000))
	if resp.Status != http.StatusCreated {
		t.Fatalf("mint credit note: status %d body %s", resp.Status, resp.Body)
	}
	var cn ordersports.MintCreditNoteResponse
	if err := json.Unmarshal(resp.Body, &cn); err != nil {
		t.Fatalf("credit note decode: %v", err)
	}
	if cn.CreditNoteID == "" || cn.NumberDisplay == "" {
		t.Fatalf("credit note response = %+v want id + number", cn)
	}

	// The note reads back by id with the invoice it is against; outside the lead scope it is the 404 of an unknown one.
	const notesPath = "/api/v1/orders/credit-notes/"
	resp = f.AuthedJSON(t, http.MethodGet, notesPath+cn.CreditNoteID, tok, nil)
	var note ordersports.CreditNoteDetailDto
	if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &note) != nil || note.Against.Kind != "invoice" ||
		note.Against.ID != ord.InvoiceID || note.Against.Number != invDto.NumberDisplay || note.Against.Date.IsZero() {
		t.Fatalf("credit note by id: %d %s, want 200 against invoice %s", resp.Status, resp.Body, ord.InvoiceID)
	}
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, tok, rep.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.SalesExecutive))
	f.GrantOverrides(t, tok, rep.MembershipID, []string{permission.IdentityPermissions.Orders.Invoices.Read}, nil)
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	for name, r := range map[string]hosttest.HttpResp{
		"outside the scope": f.AuthedJSON(t, http.MethodGet, notesPath+cn.CreditNoteID, repTok, nil),
		"unknown":           f.AuthedJSON(t, http.MethodGet, notesPath+uuid.NewString(), tok, nil),
	} {
		if r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "credit_note_not_found" {
			t.Errorf("credit note %s: %d %s, want 404 credit_note_not_found", name, r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodGet, notesPath+"nope", tok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("malformed credit note id: %d %s, want 400", r.Status, r.Body)
	}
}

// TestHTTP_Orders_CancelAndGuards covers the unhappy paths the lifecycle test
// skips: cancel requires a reason (400), cancel persists reason + terminal
// state (204), out-of-order transitions map to 409, and the whole surface is
// 401 without a bearer token.
//
// Cancel while the order is `dispatching` (409 order_dispatch_in_progress) needs the dispatch saga running, so
// it is proven in TestHTTP_DispatchSaga_CancelWhileDispatchingIsRefused (dispatch_saga_http_test.go).
func TestHTTP_Orders_CancelAndGuards(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "orderscancel")
	tok := owner.AccessToken

	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, tok), Items: hosttest.OrdersSampleItems(t, f, tok),
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create quotation: status %d body %s", resp.Status, resp.Body)
	}
	var created ordersports.CreateQuotationResponse
	if err := json.Unmarshal(resp.Body, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+created.QuotationID+"/approve", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("approve: status %d body %s", resp.Status, resp.Body)
	}
	var approved ordersports.ApproveQuotationResponse
	if err := json.Unmarshal(resp.Body, &approved); err != nil {
		t.Fatalf("decode: %v", err)
	}
	orderPath := "/api/v1/orders/orders/" + approved.OrderID

	// Skipping states → 409 invalid transition (pack from quotation_approved).
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{
		CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100,
	})
	if resp.Status != http.StatusConflict {
		t.Fatalf("premature pack: status %d want 409 body %s", resp.Status, resp.Body)
	}

	// Cancel without reason → 400.
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{})
	if resp.Status != http.StatusBadRequest {
		t.Fatalf("cancel no reason: status %d want 400 body %s", resp.Status, resp.Body)
	}

	// Cancel with reason → 204 + terminal state persisted.
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew"})
	if resp.Status != http.StatusOK {
		t.Fatalf("cancel: status %d body %s", resp.Status, resp.Body)
	}
	resp = f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil)
	var ord ordersports.OrderDto
	if err := json.Unmarshal(resp.Body, &ord); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if ord.State != "cancelled" || ord.CancellationReason != "customer withdrew" {
		t.Fatalf("order state=%s reason=%q want cancelled", ord.State, ord.CancellationReason)
	}

	// Unauthenticated → 401 on read and write.
	resp = f.AuthedJSON(t, http.MethodGet, orderPath, "", nil)
	if resp.Status != http.StatusUnauthorized {
		t.Fatalf("anon get order: status %d want 401", resp.Status)
	}
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", "", ordersports.CreateQuotationRequest{})
	if resp.Status != http.StatusUnauthorized {
		t.Fatalf("anon create quotation: status %d want 401", resp.Status)
	}

	// Unknown order → 404.
	resp = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+uuid.NewString(), tok, nil)
	if resp.Status != http.StatusNotFound {
		t.Fatalf("missing order: status %d want 404", resp.Status)
	}
}
