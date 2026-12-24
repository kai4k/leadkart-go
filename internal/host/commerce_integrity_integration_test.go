//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end tests for the commerce-integrity fixes (branch
// fix/commerce-integrity): refusals that used to be silent corruption or a
// 500 must now be a stable 422/409 with nothing written.

package host_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestHTTP_Orders_PackRefusesWhatDispatchWouldRefuse is the C10 jam: every pack
// the consignment note's rules refuse is a 422 with a stable code and leaves
// the order confirmed; a valid pack still goes through afterwards.
func TestHTTP_Orders_PackRefusesWhatDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "packjam").AccessToken
	orderPath := hosttest.OrdersConfirmedOrder(t, f, tok)
	past := time.Now().Add(-48 * time.Hour)

	for _, tc := range []struct {
		name string
		body ordersports.PackOrderRequest
		code string
	}{
		{"blank carrier", ordersports.PackOrderRequest{CarrierName: " ", BoxCount: 1, WeightGrams: 100}, "carrier_name_required"},
		{"zero boxes", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 0, WeightGrams: 100}, "box_count_invalid"},
		{"zero weight", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 0}, "weight_grams_invalid"},
		{"past delivery", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100, ExpectedDeliveryAt: &past}, "expected_delivery_not_in_future"},
	} {
		resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, tc.body)
		if resp.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, resp.Body) != tc.code {
			t.Fatalf("%s: status %d body %s; want 422 %s", tc.name, resp.Status, resp.Body, tc.code)
		}
		if got := hosttest.OrdersState(t, f, tok, orderPath); got != "confirmed" {
			t.Fatalf("%s: order state %s after refused pack, want confirmed", tc.name, got)
		}
	}

	resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok,
		ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	if resp.Status != http.StatusOK {
		t.Fatalf("valid pack: status %d body %s", resp.Status, resp.Body)
	}
}

// TestHTTP_Inventory_ZeroGSTRateIsKept is C14 over the wire: a product created
// with an explicit gst_rate_bps 0 reads back 0; one created without the field
// takes the category default; an update to 0 sticks.
func TestHTTP_Inventory_ZeroGSTRateIsKept(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "gstzero").AccessToken

	create := func(sku string, body map[string]any) string {
		t.Helper()
		body["sku"] = sku
		body["name"] = "Product " + sku
		body["dosage_form"] = "tablet"
		body["pack_size"] = "10x10"
		body["hsn_code"] = "30049099"
		resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, body)
		if resp.Status != http.StatusCreated {
			t.Fatalf("create %s: status %d body %s", sku, resp.Status, resp.Body)
		}
		var out invports.CreateProductResponse
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out.ProductID
	}
	rate := func(id string) int {
		t.Helper()
		resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products/"+id, tok, nil)
		if resp.Status != http.StatusOK {
			t.Fatalf("get product: status %d body %s", resp.Status, resp.Body)
		}
		var dto invports.ProductDto
		if err := json.Unmarshal(resp.Body, &dto); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if dto.GSTRateBps == nil {
			t.Fatalf("product %s has no GST rate", id)
		}
		return *dto.GSTRateBps
	}

	// The rate comes from the company list ONLY: a nil-rated entry (0%) is a rate like
	// any other, no rate at all is refused (there is no category default), and a product
	// moves to another entry by id.
	nilRate := hosttest.HTTPRate(t, f, tok, 0)
	fiveRate := hosttest.HTTPRate(t, f, tok, 500)
	zero := create("NIL-0", map[string]any{"gst_rate_id": nilRate})
	if got := rate(zero); got != 0 {
		t.Fatalf("a nil-rated entry stored as %d, want 0", got)
	}
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, map[string]any{
		"sku": "NIL-ABSENT", "name": "Product", "dosage_form": "tablet", "pack_size": "10x10", "hsn_code": "30049099", "product_category": "Nutraceuticals",
	})
	if resp.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.InvFieldCodes(t, resp.Body, "gst_rate_id"), []string{"required"}) {
		t.Fatalf("a product with no rate: %d %s, want 422 gst_rate_id required (no default rate)", resp.Status, resp.Body)
	}
	five := create("NIL-5", map[string]any{"gst_rate_id": fiveRate})
	resp = f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+five, tok, map[string]any{"gst_rate_id": nilRate})
	if resp.Status != http.StatusOK {
		t.Fatalf("update to the nil entry: status %d body %s", resp.Status, resp.Body)
	}
	if got := rate(five); got != 0 {
		t.Fatalf("moved to the nil entry but reads %d", got)
	}
}

// TestHTTP_Inventory_PublicMovementRouteRefusesReservationAndRelease is I3: a
// stock user must not forge or drop an order's hold through the public route.
func TestHTTP_Inventory_PublicMovementRouteRefusesReservationAndRelease(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "movetype").AccessToken
	_, batchID := hosttest.InvProductWithBatch(t, f, tok, "MOVE-1")
	path := "/api/v1/inventory/batches/" + batchID + "/movements"

	for _, typ := range []string{"reservation", "release", "bogus", ""} {
		resp := f.AuthedJSON(t, http.MethodPost, path, tok, invports.LogMovementRequest{Type: typ, Quantity: 1, Reason: "forged"})
		if resp.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, resp.Body) != "invalid_movement_type" {
			t.Fatalf("type %q: status %d body %s; want 422 invalid_movement_type", typ, resp.Status, resp.Body)
		}
	}
	// The direct public types still work; a write-off or adjustment needs a second person.
	for _, typ := range []string{"adjustment", "write_off"} {
		resp := f.AuthedJSON(t, http.MethodPost, path, tok, hosttest.InvMovementBody(typ, 1, "alone"))
		if resp.Status != http.StatusConflict || hosttest.ErrorCode(t, resp.Body) != "approval_required" {
			t.Fatalf("type %q: status %d body %s; want 409 approval_required", typ, resp.Status, resp.Body)
		}
	}
	for _, typ := range []string{"inbound", "outbound"} {
		resp := f.AuthedJSON(t, http.MethodPost, path, tok, hosttest.InvMovementBody(typ, 1, "ok"))
		if resp.Status != http.StatusCreated {
			t.Fatalf("type %q: status %d body %s; want 201", typ, resp.Status, resp.Body)
		}
	}
}

// TestHTTP_Orders_SecondTokenPaymentIsRefused is C11 (Go part): a second token receipt for an order already token_paid
// is 409 order_not_awaiting_token and records nothing (plan 2 Task 13: a token is a receipt for the order).
func TestHTTP_Orders_SecondTokenPaymentIsRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "tokentwice").AccessToken
	orderPath := hosttest.OrdersTokenPaidOrder(t, f, tok)
	orderID := strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")
	o := hosttest.ReadOrder(t, f, tok, orderID)

	resp := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25000,
		Method: "upi", Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: orderID})
	if resp.Status != http.StatusConflict || hosttest.ErrorCode(t, resp.Body) != "order_not_awaiting_token" {
		t.Fatalf("second token: status %d body %s; want 409 order_not_awaiting_token", resp.Status, resp.Body)
	}
	r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?order_id="+orderID, tok, nil)
	var list ordersports.ListReceiptsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil || len(list.Items) != 1 {
		t.Fatalf("receipts after a refused second token: %d %s, want 1", r.Status, r.Body)
	}
	if got := hosttest.OrdersState(t, f, tok, orderPath); got != "token_paid" {
		t.Fatalf("order state %s, want token_paid", got)
	}
}

// TestHTTP_Orders_PaymentsRouteRefusesToken is C12 (part): the payments route records refunds only (plan 2 Task 13), so
// kind token is 422 validation_failed and writes nothing.
func TestHTTP_Orders_PaymentsRouteRefusesToken(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "paytoken").AccessToken
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)

	resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/payments", tok, ordersports.RecordPaymentRequest{
		Kind: "token", Method: "upi", AmountPaise: 25000,
	})
	if resp.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, resp.Body) != "validation_failed" {
		t.Fatalf("token on /payments: status %d body %s; want 422 validation_failed", resp.Status, resp.Body)
	}
	if n := hosttest.OrdersPaymentCount(t, f, tok, orderPath); n != 0 {
		t.Fatalf("payments after refused token = %d, want 0", n)
	}
	if got := hosttest.OrdersState(t, f, tok, orderPath); got != "quotation_approved" {
		t.Fatalf("order state %s, want quotation_approved", got)
	}
}

// TestHTTP_Orders_CreditNotesCappedAtInvoice is C12 (part) and GOR-I6: the notes on one invoice never
// credit more than its line holds (90000 taxable, CGST 8100 + SGST 8100 within Karnataka), each note
// carries its heads worked out on the invoice's place of supply, and the notes add up to the invoice
// (106200) to the paisa.
func TestHTTP_Orders_CreditNotesCappedAtInvoice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "cnnotecap").AccessToken
	orderPath := hosttest.OrdersInvoicedOrder(t, f, tok)
	mint := func(taxable int64) (int, []byte) {
		resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/credit-notes", tok, hosttest.CreditLine("return", taxable))
		return resp.Status, resp.Body
	}
	refused := func(stage string, st int, body []byte) {
		t.Helper()
		var er struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		if st != http.StatusUnprocessableEntity || json.Unmarshal(body, &er) != nil || er.Error != "credit_note_exceeds_invoice" ||
			len(er.Errors["lines[0].taxable_value_paise"]) != 1 {
			t.Fatalf("%s: status %d body %s; want 422 credit_note_exceeds_invoice on lines[0].taxable_value_paise", stage, st, body)
		}
	}

	st, body := mint(90001)
	refused("over the line", st, body)
	if st, body := mint(80000); st != http.StatusCreated {
		t.Fatalf("80000: status %d body %s", st, body)
	}
	st, body = mint(10001)
	refused("10001 after 80000", st, body)
	if st, body := mint(10000); st != http.StatusCreated {
		t.Fatalf("10000 (the exact remainder): status %d body %s", st, body)
	}
	st, body = mint(1)
	refused("1 after the invoice is fully credited", st, body)

	var list ordersports.ListCreditNotesResponse
	if r := f.AuthedJSON(t, http.MethodGet, orderPath+"/credit-notes", tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil || len(list.CreditNotes) != 2 {
		t.Fatalf("list credit notes: %d %s", r.Status, r.Body)
	}
	first, last := list.CreditNotes[0], list.CreditNotes[1]
	if first.TaxableValuePaise != 80000 || first.CGSTPaise != 7200 || first.SGSTPaise != 7200 || first.IGSTPaise != 0 || first.AmountPaise != 94400 ||
		len(first.Lines) != 1 || first.Lines[0].HSNCode != "30049099" || first.Lines[0].GSTRateBps != 1800 {
		t.Errorf("first note %+v, want 80000 taxable, CGST 7200 + SGST 7200, 94400, the line's HSN and rate", first)
	}
	if last.CGSTPaise != 900 || last.SGSTPaise != 900 || first.AmountPaise+last.AmountPaise != 106200 {
		t.Errorf("last note %+v: it takes what is left of each head, and the notes add up to the invoice's 106200", last)
	}
}

// TestHTTP_Orders_ConcurrentCreditNotesCannotExceedInvoice fires many notes at
// once on a fresh invoice: the order row lock must let exactly the notes that
// fit through (4 x 20000 <= 90000 taxable < 5 x 20000).
func TestHTTP_Orders_ConcurrentCreditNotesCannotExceedInvoice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "cnnoterace").AccessToken
	orderPath := hosttest.OrdersInvoicedOrder(t, f, tok)

	const workers = 10
	statuses := make(chan int, workers)
	for range workers {
		go func() {
			resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/credit-notes", tok, hosttest.CreditLine("race", 20000))
			statuses <- resp.Status
		}()
	}
	created := 0
	for range workers {
		switch st := <-statuses; st {
		case http.StatusCreated:
			created++
		case http.StatusUnprocessableEntity:
		default:
			t.Fatalf("unexpected status %d from a concurrent credit note", st)
		}
	}
	if created != 4 {
		t.Fatalf("created %d notes of 20000 taxable on a 90000 taxable invoice, want exactly 4", created)
	}
}

// TestHTTP_Orders_TextOverItsDatabaseLimitIs422 is I6: a payment reference over
// 100, payment notes over 2000, a cancel reason over 1000 and a credit-note
// reason over 1000 characters were database CHECK violations (500). Each is a
// field-named 422 now; the value at the limit still goes through.
func TestHTTP_Orders_TextOverItsDatabaseLimitIs422(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "ordertext").AccessToken
	want := func(stage string, status int, body []byte, code string) {
		t.Helper()
		if status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, body) != code {
			t.Fatalf("%s: status %d body %s; want 422 %s", stage, status, body, code)
		}
	}

	// Money fields: a receipt (money received) and the payments route (a refund).
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	o := hosttest.ReadOrder(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/"))
	receipt := func(reference, notes string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25000,
			Method: "upi", Reference: reference, Notes: notes, ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly)})
	}
	resp := receipt(strings.Repeat("r", 101), "")
	want("receipt reference 101", resp.Status, resp.Body, "reference_too_long")
	resp = receipt(strings.Repeat("é", 100), strings.Repeat("n", 2000))
	if resp.Status != http.StatusCreated {
		t.Fatalf("receipt at the limits: status %d body %s; want 201", resp.Status, resp.Body)
	}
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/payments", tok, ordersports.RecordPaymentRequest{
		Kind: "refund", Method: "upi", AmountPaise: 100, ExternalReference: strings.Repeat("r", 101),
	})
	want("payment reference 101", resp.Status, resp.Body, "external_reference_too_long")
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/payments", tok, ordersports.RecordPaymentRequest{
		Kind: "refund", Method: "upi", AmountPaise: 100, Notes: strings.Repeat("n", 2001),
	})
	want("payment notes 2001", resp.Status, resp.Body, "notes_too_long")

	// Cancel reason.
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: strings.Repeat("c", 1001), Money: "keep_as_advance"})
	want("cancel reason 1001", resp.Status, resp.Body, "reason_too_long")
	if got := hosttest.OrdersState(t, f, tok, orderPath); got == "cancelled" {
		t.Fatal("refused cancel changed the order")
	}
	// A refund reference over 100 characters (I2): its refund payment could never be written, so the cancel refuses it.
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "refund",
		Refund: &ordersports.RefundInstruction{Method: "neft", Reference: strings.Repeat("r", 101), RefundedOn: expiry.BusinessDay(time.Now(), 330).Format(time.DateOnly)}})
	if resp.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, resp.Body) != "validation_failed" ||
		!slices.Equal(hosttest.CsFieldErrors(t, resp)["refund.reference"], []string{"too_long"}) {
		t.Fatalf("refund reference 101: status %d body %s; want 422 errors[refund.reference] too_long", resp.Status, resp.Body)
	}
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: strings.Repeat("é", 1000), Money: "keep_as_advance"})
	if resp.Status != http.StatusOK {
		t.Fatalf("cancel reason at 1000: status %d body %s; want 200", resp.Status, resp.Body)
	}

	// Credit-note reason.
	invoiced := hosttest.OrdersInvoicedOrder(t, f, tok)
	resp = f.AuthedJSON(t, http.MethodPost, invoiced+"/credit-notes", tok,
		hosttest.CreditLine(strings.Repeat("c", 1001), 100))
	want("credit note reason 1001", resp.Status, resp.Body, "reason_too_long")
}

// TestHTTP_Dispatch_TextOverItsDatabaseLimitIs422: docket number over 100 and
// failure reason over 1000 characters, plus a carrier over 200.
func TestHTTP_Dispatch_TextOverItsDatabaseLimitIs422(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "dispatchtext").AccessToken
	want := func(stage string, status int, body []byte, code string) {
		t.Helper()
		if status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, body) != code {
			t.Fatalf("%s: status %d body %s; want 422 %s", stage, status, body, code)
		}
	}
	// the order is looked up before the input is judged (ADR 0076 W2: 404 before 422), so it must exist
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: hosttest.InvoicedOrderID(t, f, tok, "DISP-TXT-0"), CarrierName: strings.Repeat("c", 201), BoxCount: 1, WeightGrams: 100,
	})
	want("carrier 201", resp.Status, resp.Body, "carrier_name_too_long")

	notes := 0
	create := func() string {
		notes++
		resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
			OrderID: hosttest.InvoicedOrderID(t, f, tok, fmt.Sprintf("DISP-TXT-%d", notes)), CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100,
		})
		var out dispatchports.CreateConsignmentNoteResponse
		if err := json.Unmarshal(resp.Body, &out); err != nil || resp.Status != http.StatusCreated {
			t.Fatalf("create note: status %d body %s", resp.Status, resp.Body)
		}
		return "/api/v1/dispatch/consignment-notes/" + out.ConsignmentNoteID
	}
	base := create()
	resp = f.AuthedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: strings.Repeat("d", 101)})
	want("docket 101", resp.Status, resp.Body, "docket_number_too_long")
	resp = f.AuthedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: strings.Repeat("é", 100)})
	if resp.Status != http.StatusOK {
		t.Fatalf("docket at 100: status %d body %s; want 200", resp.Status, resp.Body)
	}

	base = create()
	resp = f.AuthedJSON(t, http.MethodPost, base+"/failed", tok, dispatchports.MarkFailedRequest{Reason: strings.Repeat("f", 1001)})
	want("failure reason 1001", resp.Status, resp.Body, "reason_too_long")
	resp = f.AuthedJSON(t, http.MethodPost, base+"/failed", tok, dispatchports.MarkFailedRequest{Reason: strings.Repeat("é", 1000)})
	if resp.Status != http.StatusOK {
		t.Fatalf("failure reason at 1000: status %d body %s; want 200", resp.Status, resp.Body)
	}
}

// TestHTTP_Inventory_HSNRule is I7 over the wire: 0402 (a real chapter 04 code)
// is accepted; 5, 7, 9 and 10 digits are 422 (the old Product rule took them).
func TestHTTP_Inventory_HSNRule(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "hsnrule").AccessToken
	hsnRate := hosttest.HTTPRate(t, f, tok, 500)
	create := func(sku, hsn string) (int, []byte) {
		resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, invports.CreateProductRequest{
			SKU: sku, Name: "Product " + sku, DosageForm: "tablet", PackSize: "10x10", HSNCode: hsn, GSTRateID: hsnRate,
		})
		return resp.Status, resp.Body
	}
	if st, body := create("HSN-0402", "0402"); st != http.StatusCreated {
		t.Fatalf("hsn 0402: status %d body %s; want 201", st, body)
	}
	if st, body := create("HSN-SP", " 30049099 "); st != http.StatusCreated {
		t.Fatalf("padded hsn: status %d body %s; want 201 (trimmed)", st, body)
	}
	for i, hsn := range []string{"30041", "3004102", "300410200", "3004102000", "300", "3004XX"} {
		if st, body := create("HSN-BAD-"+string(rune('A'+i)), hsn); st != http.StatusUnprocessableEntity {
			t.Fatalf("hsn %q: status %d body %s; want 422", hsn, st, body)
		}
	}
}
