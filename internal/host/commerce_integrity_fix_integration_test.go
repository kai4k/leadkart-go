//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end tests for the fix round after the commerce-integrity review
// (branch fix/commerce-integrity; .superpowers/sdd/review-commerce-integrity.md).

package host_test

import (
	"encoding/json"
	"net/http"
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

// nul is a value holding U+0000: valid JSON ("\u0000"), impossible to store in a
// PostgreSQL text or jsonb value.
const nul = "bad\x00value"

// TestHTTP_Commerce_NULInTextIs422NeverA500 is M1 (and I2 over the wire): every
// free-text input of the orders, dispatch and inventory write routes refuses a
// value holding U+0000 with a 422 and a code that names the field, before any
// write. Each used to reach the insert and answer 500 (SQLSTATE 22021 / 22P05);
// a NUL in the pack's carrier name was worse: 204, order packed, and the
// consignment note then failed on every delivery of the event.
func TestHTTP_Commerce_NULInTextIs422NeverA500(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "nultext").AccessToken
	want := func(stage string, r hosttest.HttpResp, code string) {
		t.Helper()
		if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != code {
			t.Errorf("%s: status %d body %s; want 422 %s", stage, r.Status, r.Body, code)
		}
		if strings.Contains(string(r.Body), "bad") {
			t.Errorf("%s: the refusal echoes the value: %s", stage, r.Body)
		}
	}
	post := func(path string, body any) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, path, tok, body)
	}

	// ----- orders: quotations -------------------------------------------------
	// A line's SKU and description are the product master's (price integrity): a line that carries
	// either is refused before its text is looked at, so the NUL cases of those two fields are gone.
	quotes := "/api/v1/orders/quotations"
	lead := f.LeadFor(t, tok) // the customer must exist: an unknown lead is 404 before the text is looked at
	want("quotation note", post(quotes, ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: hosttest.OrdersSampleItems(t, f, tok), Note: nul}), "note_invalid_characters")
	// An id is not free text: it was already refused as a malformed UUID.
	if r := post(quotes, ordersports.CreateQuotationRequest{CustomerLeadID: lead,
		Items: []ordersports.QuotationLineRequest{{ProductID: nul, Quantity: 1}}}); r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_body" {
		t.Errorf("quotation item product id: status %d body %s; want 400 invalid_body", r.Status, r.Body)
	}

	resp := post(quotes, ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: hosttest.OrdersSampleItems(t, f, tok)})
	var q ordersports.CreateQuotationResponse
	if err := json.Unmarshal(resp.Body, &q); err != nil || resp.Status != http.StatusCreated {
		t.Fatalf("create quotation: status %d body %s", resp.Status, resp.Body)
	}
	want("revise note", post(quotes+"/"+q.QuotationID+"/revise", ordersports.ReviseQuotationRequest{Items: hosttest.OrdersSampleItems(t, f, tok), Note: nul}), "note_invalid_characters")
	want("reject reason", post(quotes+"/"+q.QuotationID+"/reject", ordersports.RejectQuotationRequest{Reason: nul}), "reason_invalid_characters")

	// ----- orders: payments, cancel, pack, credit note --------------------------
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	o := hosttest.ReadOrder(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/"))
	token := func(reference, notes string) ordersports.RecordReceiptRequest {
		return ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25000, Method: "upi", Reference: reference, Notes: notes,
			ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: o.ID}
	}
	want("token receipt reference", post(hosttest.ReceiptsPath, token(nul, "")), "reference_invalid_characters")
	want("token receipt notes", post(hosttest.ReceiptsPath, token("", nul)), "notes_invalid_characters")
	if got := hosttest.OrdersState(t, f, tok, orderPath); got != "quotation_approved" {
		t.Fatalf("a refused token receipt moved the order to %s", got)
	}
	want("payment reference", post(orderPath+"/payments", ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 100, ExternalReference: nul}), "external_reference_invalid_characters")
	want("payment notes", post(orderPath+"/payments", ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 100, Notes: nul}), "notes_invalid_characters")
	if n := hosttest.OrdersPaymentCount(t, f, tok, orderPath); n != 0 {
		t.Fatalf("a refused payment was recorded: %d rows", n)
	}
	want("cancel reason", post(orderPath+"/cancel", ordersports.CancelOrderRequest{Reason: nul}), "reason_invalid_characters")
	// a refund reference holding NUL (I2): refused at the cancel, before the settlement could meet it
	refundRef := post(orderPath+"/cancel", ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "refund",
		Refund: &ordersports.RefundInstruction{Method: "neft", Reference: nul, RefundedOn: expiry.BusinessDay(time.Now(), 330).Format(time.DateOnly)}})
	want("cancel refund reference", refundRef, "validation_failed")
	if got := hosttest.CsFieldErrors(t, refundRef)["refund.reference"]; len(got) != 1 || got[0] != "invalid_characters" {
		t.Errorf("cancel refund reference: errors %v; want refund.reference invalid_characters", got)
	}
	if got := hosttest.OrdersState(t, f, tok, orderPath); got != "quotation_approved" {
		t.Fatalf("a refused cancel moved the order to %s", got)
	}

	confirmed := hosttest.OrdersConfirmedOrder(t, f, tok)
	want("pack carrier", post(confirmed+"/pack", ordersports.PackOrderRequest{CarrierName: "Blue\x00Dart", BoxCount: 1, WeightGrams: 100}), "carrier_name_invalid_characters")
	if got := hosttest.OrdersState(t, f, tok, confirmed); got != "confirmed" {
		t.Fatalf("a refused pack moved the order to %s (the saga would jam on the consignment note)", got)
	}

	invoiced := hosttest.OrdersInvoicedOrder(t, f, tok)
	want("credit note reason", post(invoiced+"/credit-notes", hosttest.CreditLine(nul, 100)), "reason_invalid_characters")

	// ----- dispatch -------------------------------------------------------------
	notes := "/api/v1/dispatch/consignment-notes"
	// the order must exist: it is looked up before the input is judged (ADR 0076 W2, 404 before 422)
	want("consignment carrier", post(notes, dispatchports.CreateConsignmentNoteRequest{OrderID: hosttest.InvoicedOrderID(t, f, tok, "NUL-DISP-0"), CarrierName: "Blue\x00Dart", BoxCount: 1, WeightGrams: 100}), "carrier_name_invalid_characters")
	newNote := func() string {
		r := post(notes, dispatchports.CreateConsignmentNoteRequest{OrderID: hosttest.InvoicedOrderID(t, f, tok, "NUL-DISP"), CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
		var out dispatchports.CreateConsignmentNoteResponse
		if err := json.Unmarshal(r.Body, &out); err != nil || r.Status != http.StatusCreated {
			t.Fatalf("create note: status %d body %s", r.Status, r.Body)
		}
		return notes + "/" + out.ConsignmentNoteID
	}
	base := newNote()
	want("docket number", post(base+"/dispatch", dispatchports.MarkDispatchedRequest{DocketNumber: nul}), "docket_number_invalid_characters")
	want("failure reason", post(base+"/failed", dispatchports.MarkFailedRequest{Reason: nul}), "reason_invalid_characters")

	// ----- inventory (its refusals keep the one code it has always used) ---------
	products := "/api/v1/inventory/products"
	rate500 := hosttest.HTTPRate(t, f, tok, 500)
	product := func(edit func(*invports.CreateProductRequest)) invports.CreateProductRequest {
		p := invports.CreateProductRequest{SKU: "NUL-" + uuid.NewString()[:8], Name: "Product", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: rate500}
		edit(&p)
		return p
	}
	want("product sku", post(products, product(func(p *invports.CreateProductRequest) { p.SKU = nul })), "validation_failed")
	want("product name", post(products, product(func(p *invports.CreateProductRequest) { p.Name = nul })), "validation_failed")
	want("product dosage form", post(products, product(func(p *invports.CreateProductRequest) { p.DosageForm = nul })), "validation_failed")
	want("product pack size", post(products, product(func(p *invports.CreateProductRequest) { p.PackSize = nul })), "validation_failed")
	want("product manufacturer", post(products, product(func(p *invports.CreateProductRequest) { p.Manufacturer = nul })), "validation_failed")

	productID, batchID := hosttest.InvProductWithBatch(t, f, tok, "NULOK-1")
	bad := nul
	want("update name", f.AuthedJSON(t, http.MethodPatch, products+"/"+productID, tok, invports.UpdateProductRequest{Name: &bad}), "validation_failed")
	want("update manufacturer", f.AuthedJSON(t, http.MethodPatch, products+"/"+productID, tok, invports.UpdateProductRequest{Manufacturer: &bad}), "validation_failed")

	batch := func(edit func(*invports.AddBatchRequest)) invports.AddBatchRequest {
		b := invports.AddBatchRequest{BatchNumber: "B-" + uuid.NewString()[:8], ManufactureDate: time.Now().AddDate(0, -3, 0), ExpiryMonth: expiry.PrintedMonth(time.Now().AddDate(2, 0, 0)),
			ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 25000, PurchasePricePaise: 18000}
		edit(&b)
		return b
	}
	batches := products + "/" + productID + "/batches"
	want("batch number", post(batches, batch(func(b *invports.AddBatchRequest) { b.BatchNumber = nul })), "validation_failed")
	want("batch manufacturer", post(batches, batch(func(b *invports.AddBatchRequest) { b.ManufacturerName = nul })), "validation_failed")
	want("batch licence", post(batches, batch(func(b *invports.AddBatchRequest) { b.ManufacturingLicenceNumber = nul })), "validation_failed")

	moves := "/api/v1/inventory/batches/" + batchID + "/movements"
	want("movement reason", post(moves, invports.LogMovementRequest{Type: "inbound", Quantity: 1, Reason: nul}), "validation_failed")
	want("movement source reference", post(moves, invports.LogMovementRequest{Type: "inbound", Quantity: 1, Reason: "ok", SourceReference: &bad}), "validation_failed")

	// The list filters are text too: %00 in a filter is a 400, not a 500.
	for _, param := range []string{"search", "dosage_form", "manufacturer"} {
		r := f.AuthedJSON(t, http.MethodGet, products+"?"+param+"=a%00b", tok, nil)
		if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_query" {
			t.Errorf("list filter %s with NUL: status %d body %s; want 400 invalid_query", param, r.Status, r.Body)
		}
	}

	// Multi-line notes stay valid: only U+0000 is refused in free text.
	if r := post(hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: f.LeadFor(t, tok), AmountPaise: 100, Method: "upi",
		Notes: "line one\nline two\tcash", ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly)}); r.Status != http.StatusCreated {
		t.Errorf("multi-line receipt notes: status %d body %s; want 201", r.Status, r.Body)
	}
}

// TestHTTP_Idempotency_A204CommandIsReplayed is I4, through the real public chain
// and the Postgres store. A command answered without a body was once never stored
// (the store's response_body column is NOT NULL and the failed write was discarded),
// so a retry with the same X-Command-Id of a write that committed but whose answer
// was lost ran again and answered a false failure. The retry must answer what the
// first call answered, marked as a replay: every order command below is replayed
// the same way.
func TestHTTP_Idempotency_A204CommandIsReplayed(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	tok := f.RegisterAndLogin(t, "idem204").AccessToken
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)

	send := func(path string, body any, commandID string) hosttest.HttpResp {
		t.Helper()
		return f.DoWithHeaders(t, http.MethodPost, path, tok, body,
			map[string]string{"X-Forwarded-For": "198.51.100.77", "X-Command-Id": commandID})
	}
	retried := func(stage, path string, body any) {
		t.Helper()
		id := uuid.NewString()
		first := send(path, body, id)
		if first.Status != http.StatusOK || first.Header.Get("X-Idempotent-Replay") != "" || len(first.Body) == 0 {
			t.Fatalf("%s: first call status %d replay=%q body %s; want a fresh 200 with the updated resource", stage, first.Status, first.Header.Get("X-Idempotent-Replay"), first.Body)
		}
		again := send(path, body, id)
		if again.Status != http.StatusOK || again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
			t.Fatalf("%s: retry with the same X-Command-Id: status %d replay=%q body %s; want 200 with the first answer's body and X-Idempotent-Replay: true",
				stage, again.Status, again.Header.Get("X-Idempotent-Replay"), again.Body)
		}
	}

	// the token is a receipt for the order (plan 2 Task 13); its record's replay is TestHTTP_OrdersCreditWrites_ReplayWritesOnce
	hosttest.PayToken(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/"), 25000)

	// Every order command is replayed the same way.
	retried("confirm", orderPath+"/confirm", nil)
	hosttest.EnsureStockHeld(t, f, tok, orderPath)
	retried("pack", orderPath+"/pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	retried("cancel", orderPath+"/cancel", ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"})
}

// TestHTTP_Inventory_LimitsCountCharactersNotBytes is M2 over the wire and
// against the real column CHECKs (length() counts characters): a Devanagari
// value AT each limit is accepted and stored (it used to be refused: the domain
// counted bytes, 3 per letter), and one character more is a 422, not a 500.
func TestHTTP_Inventory_LimitsCountCharactersNotBytes(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "hindilimits").AccessToken
	dev := func(n int) string { return strings.Repeat("क", n) }
	products := "/api/v1/inventory/products"
	refused := func(stage string, r hosttest.HttpResp) {
		t.Helper()
		if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "validation_failed" {
			t.Errorf("%s: status %d body %s; want 422 validation_failed", stage, r.Status, r.Body)
		}
	}

	// Product: every text field at its limit, in Devanagari.
	atLimit := invports.CreateProductRequest{
		SKU: dev(64), Name: dev(200), DosageForm: dev(50), PackSize: dev(100), HSNCode: "30049099",
		GSTRateID: hosttest.HTTPRate(t, f, tok, 500), Manufacturer: dev(200),
	}
	resp := f.AuthedJSON(t, http.MethodPost, products, tok, atLimit)
	var p invports.CreateProductResponse
	if err := json.Unmarshal(resp.Body, &p); err != nil || resp.Status != http.StatusCreated {
		t.Fatalf("product with every field at its limit in Devanagari: status %d body %s; want 201", resp.Status, resp.Body)
	}
	for field, edit := range map[string]func(*invports.CreateProductRequest){
		"sku":          func(r *invports.CreateProductRequest) { r.SKU = dev(65) },
		"name":         func(r *invports.CreateProductRequest) { r.Name = dev(201) },
		"dosage_form":  func(r *invports.CreateProductRequest) { r.DosageForm = dev(51) },
		"pack_size":    func(r *invports.CreateProductRequest) { r.PackSize = dev(101) },
		"manufacturer": func(r *invports.CreateProductRequest) { r.Manufacturer = dev(201) },
	} {
		over := atLimit
		over.SKU = "OVER-" + uuid.NewString()[:8]
		edit(&over)
		refused("product "+field+" one over", f.AuthedJSON(t, http.MethodPost, products, tok, over))
	}

	// Batch: number, manufacturer and licence at their limits.
	batches := products + "/" + p.ProductID + "/batches"
	batch := invports.AddBatchRequest{
		BatchNumber: dev(100), ManufactureDate: time.Now().AddDate(0, -3, 0), ExpiryMonth: expiry.PrintedMonth(time.Now().AddDate(2, 0, 0)),
		ManufacturerName: dev(200), ManufacturingLicenceNumber: dev(100), MRPPaise: 25000, PurchasePricePaise: 18000,
	}
	resp = f.AuthedJSON(t, http.MethodPost, batches, tok, batch)
	var b invports.AddBatchResponse
	if err := json.Unmarshal(resp.Body, &b); err != nil || resp.Status != http.StatusCreated {
		t.Fatalf("batch with every field at its limit in Devanagari: status %d body %s; want 201", resp.Status, resp.Body)
	}
	over := batch
	over.BatchNumber = dev(101)
	refused("batch number one over", f.AuthedJSON(t, http.MethodPost, batches, tok, over))

	// Movement: reason 500 and source reference 200.
	moves := "/api/v1/inventory/batches/" + b.BatchID + "/movements"
	ref := dev(200)
	resp = f.AuthedJSON(t, http.MethodPost, moves, tok, invports.LogMovementRequest{Type: "inbound", Quantity: 5, Reason: dev(500), SourceReference: &ref})
	if resp.Status != http.StatusCreated {
		t.Fatalf("movement with a 500-character Devanagari reason: status %d body %s; want 201", resp.Status, resp.Body)
	}
	refused("movement reason one over", f.AuthedJSON(t, http.MethodPost, moves, tok, invports.LogMovementRequest{Type: "inbound", Quantity: 5, Reason: dev(501)}))
	longRef := dev(201)
	refused("movement source reference one over", f.AuthedJSON(t, http.MethodPost, moves, tok,
		invports.LogMovementRequest{Type: "inbound", Quantity: 5, Reason: "ok", SourceReference: &longRef}))
}
