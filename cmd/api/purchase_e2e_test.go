//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real adapters against a real Postgres; virtual time cannot
// model that.
//
// arch-test:raw-sql-justified — the proofs read the stock ledger and the document counters directly: no
// API lists the movements of a batch by reference, and none shows a counter.

// The Purchase module end to end on a real Postgres: a goods receipt moves the order and Inventory's
// stock in ONE transaction, a bill splits the GST, a payment settles named bills, a debit note sends
// quarantined stock back, and each attack (over-receipt, a bill entered twice, an over-allocation) writes
// nothing.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

const purchaseBase = "/api/v1/purchase"

// purchaseRig is a company with a GSTIN in Karnataka (state 29), a product and a manufacturer in Maharashtra.
type purchaseRig struct {
	f          e2eFixture
	tok        string
	reg        registeredTenant
	productID  string
	supplierID string
}

func newPurchaseRig(t *testing.T) purchaseRig {
	t.Helper()
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "purchase")
	r := purchaseRig{f: f, tok: reg.AccessToken, reg: reg}
	if x := f.authedJSON(t, http.MethodPatch, "/api/v1/tenants/"+reg.TenantID+"/statutory", r.tok,
		map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F", "drug_licence_number": "KA-W-22B-12345"}); x.status != http.StatusOK {
		t.Fatalf("company statutory: %d %s", x.status, x.body)
	}
	rate := e2eRate(t, f, r.tok, 1200)
	p := f.authedJSON(t, http.MethodPost, "/api/v1/inventory/products", r.tok, invports.CreateProductRequest{
		SKU: "PUR-001", Name: "Paracetamol 500", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: rate})
	if p.status != http.StatusCreated {
		t.Fatalf("create product: %d %s", p.status, p.body)
	}
	r.productID, _ = invObj(t, p.body)["product_id"].(string)
	s := f.authedJSON(t, http.MethodPost, purchaseBase+"/suppliers", r.tok, purchaseports.SupplierRequest{
		Name: ptr("Sun Remedies"), Kind: ptr("manufacturer"), GSTIN: ptr("27AAAPL1234C1Z5"), PaymentTermsDays: intPtr(30),
		DrugLicence: ptr("MH-21B-12345"), MfgLicence: ptr("MFG/MH/77")})
	if s.status != http.StatusCreated {
		t.Fatalf("create supplier: %d %s", s.status, s.body)
	}
	r.supplierID, _ = invObj(t, s.body)["id"].(string)
	return r
}

func ptr(s string) *string { return &s }
func intPtr(n int) *int    { return &n }

func (r purchaseRig) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	x := r.f.authedJSON(t, http.MethodPost, purchaseBase+path, r.tok, body)
	var out map[string]any
	if len(x.body) > 0 {
		if err := json.Unmarshal(x.body, &out); err != nil {
			t.Fatalf("POST %s: undecodable answer %q: %v", path, x.body, err)
		}
	}
	return x.status, out
}

func (r purchaseRig) get(t *testing.T, path string) map[string]any {
	t.Helper()
	x := r.f.authedJSON(t, http.MethodGet, purchaseBase+path, r.tok, nil)
	if x.status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, x.status, x.body)
	}
	return invObj(t, x.body)
}

// codeOf reads the problem code of an error body.
func codeOf(out map[string]any) string {
	c, _ := out["error"].(string)
	return c
}

func (r purchaseRig) placedOrder(t *testing.T) string {
	t.Helper()
	st, out := r.post(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: r.supplierID, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: r.productID, OrderedQty: 100, FreeQty: 10, RatePaise: 5000}}})
	if st != http.StatusCreated {
		t.Fatalf("create order: %d %v", st, out)
	}
	id, _ := out["id"].(string)
	if st, out = r.post(t, "/orders/"+id+"/placements", nil); st != http.StatusOK {
		t.Fatalf("place order: %d %v", st, out)
	}
	return id
}

func (r purchaseRig) receipt(poID string, qty, free, rejected int64) purchaseports.GoodsReceiptRequest {
	exp := expiry.MonthEnd(time.Now().UTC().Year(), time.Now().UTC().Month()+18).Format(time.DateOnly)
	return purchaseports.GoodsReceiptRequest{SupplierID: r.supplierID, PurchaseOrderID: poID, SupplierRef: "CH-1", ReceivedOn: time.Now().UTC().Format(time.DateOnly),
		Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: r.productID, POLineNo: 1, BatchNumber: "LOT-1", MfgDate: "2026-01-15",
			ExpiryDate: exp, MRPPaise: 12000, ReceivedQty: qty, FreeQty: free, RejectedQty: rejected}}}
}

func (r purchaseRig) batchOf(t *testing.T, grnID string) (id string, onHand, quarantined int64) {
	t.Helper()
	lines, _ := r.get(t, "/goods-receipts/"+grnID)["lines"].([]any)
	id, _ = lines[0].(map[string]any)["batch_id"].(string)
	b := r.f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, r.tok, nil)
	var dto invports.BatchDto
	if err := json.Unmarshal(b.body, &dto); err != nil || b.status != http.StatusOK {
		t.Fatalf("read batch: %d %s %v", b.status, b.body, err)
	}
	return id, dto.QuantityOnHand, dto.QuantityQuarantined
}

func TestE2E_Purchase_OrderToPaymentAndReturn(t *testing.T) {
	r := newPurchaseRig(t)
	po := r.placedOrder(t)

	// the goods come in: 60 accepted + 6 free into stock, 3 rejected stay on the truck; the order moves
	st, out := r.post(t, "/goods-receipts", r.receipt(po, 60, 6, 3))
	if st != http.StatusCreated || out["number"] != "GRN-0001" {
		t.Fatalf("post receipt: %d %v", st, out)
	}
	grn, _ := out["id"].(string)
	batchID, onHand, _ := r.batchOf(t, grn)
	if onHand != 66 {
		t.Fatalf("batch on hand %d, want 66 (60 accepted + 6 free)", onHand)
	}
	if got := r.get(t, "/orders/"+po)["state"]; got != "part_received" {
		t.Fatalf("order state %v, want part_received", got)
	}

	// attack: an over-receipt (66 taken + 45 > 110 ordered with the scheme units) writes nothing
	if st, out = r.post(t, "/goods-receipts", r.receipt(po, 45, 0, 0)); st != http.StatusConflict || codeOf(out) != "over_receipt" {
		t.Fatalf("over-receipt: %d %v, want 409 over_receipt", st, out)
	}
	if _, onHand, _ = r.batchOf(t, grn); onHand != 66 {
		t.Fatalf("a refused receipt moved stock to %d", onHand)
	}
	// the batch number names ONE batch: another expiry is refused, not merged
	bad := r.receipt(po, 1, 0, 0)
	bad.Lines[0].ExpiryDate = expiry.MonthEnd(time.Now().UTC().Year()+3, 1).Format(time.DateOnly)
	if st, out = r.post(t, "/goods-receipts", bad); st != http.StatusConflict || codeOf(out) != "batch_mismatch" {
		t.Fatalf("batch mismatch: %d %v, want 409 batch_mismatch", st, out)
	}

	// the bill: 40 units, inter-state (supplier 27, company 29) so IGST; 40 x 50.00 + 12% = 2,240.00
	billReq := purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/0042", BillDate: time.Now().UTC().Format(time.DateOnly),
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}}
	st, out = r.post(t, "/bills", billReq)
	if st != http.StatusCreated || out["number"] != "PB-0001" {
		t.Fatalf("post bill: %d %v", st, out)
	}
	bill, _ := out["id"].(string)
	b := r.get(t, "/bills/"+bill)
	if b["igst_paise"].(float64) != 24000 || b["cgst_paise"].(float64) != 0 || b["total_paise"].(float64) != 224000 {
		t.Fatalf("bill tax: %v", b)
	}
	// attack: the same invoice again, however it is typed
	again := billReq
	again.InvoiceNo = "inv-0042"
	if st, out = r.post(t, "/bills", again); st != http.StatusConflict || codeOf(out) != "duplicate_bill" {
		t.Fatalf("duplicate bill: %d %v, want 409 duplicate_bill", st, out)
	}
	// attack: billing more than was received and not yet billed
	over := purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/0043", BillDate: billReq.BillDate,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 21}}}
	if st, out = r.post(t, "/bills", over); st != http.StatusConflict || codeOf(out) != "over_billed" {
		t.Fatalf("over-billing: %d %v, want 409 over_billed", st, out)
	}

	// the payment settles the bill by name; an over-allocation writes nothing
	payment := func(amount, alloc int64) purchaseports.PaymentRequest {
		return purchaseports.PaymentRequest{SupplierID: r.supplierID, AmountPaise: amount, Method: "neft", Reference: "UTR1", PaidOn: billReq.BillDate,
			Allocations: []purchaseports.AllocationDto{{BillID: bill, AmountPaise: alloc}}}
	}
	if st, out = r.post(t, "/payments", payment(300000, 224001)); st != http.StatusConflict || codeOf(out) != "exceeds_outstanding" {
		t.Fatalf("over-allocation: %d %v, want 409 exceeds_outstanding", st, out)
	}
	if got := r.get(t, "/bills/"+bill)["outstanding_paise"].(float64); got != 224000 {
		t.Fatalf("a refused payment changed the bill to %v", got)
	}
	if st, out = r.post(t, "/payments", payment(250000, 100000)); st != http.StatusCreated || out["number"] != "PAY-0001" {
		t.Fatalf("pay: %d %v", st, out)
	}
	if got := r.get(t, "/bills/"+bill)["outstanding_paise"].(float64); got != 124000 {
		t.Fatalf("outstanding %v, want 124000", got)
	}
	if sup := r.get(t, "/suppliers/"+r.supplierID); sup["outstanding_paise"].(float64) != 124000 || sup["on_account_paise"].(float64) != 150000 {
		t.Fatalf("supplier balance: %v", sup)
	}
	// payables ageing: the bill is due in 30 days, so it is not yet due
	if ag := r.get(t, "/payables/ageing-buckets"); ag["not_due"].(map[string]any)["amount_paise"].(float64) != 124000 {
		t.Fatalf("ageing: %v", ag)
	}

	// the return: 10 units are set apart in Inventory, then go back on a debit note that lowers the bill
	mv := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.tok, invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"})
	if mv.status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.status, mv.body)
	}
	note := purchaseports.DebitNoteRequest{SupplierID: r.supplierID, BillID: bill, Reason: "expired", Lines: []purchaseports.DebitNoteLineDto{
		{ProductID: r.productID, BatchID: batchID, Qty: 10, RatePaise: 5000, GSTRateBps: 1200}}}
	if st, out = r.post(t, "/debit-notes", note); st != http.StatusCreated || out["number"] != "DN-0001" {
		t.Fatalf("debit note: %d %v", st, out)
	}
	if _, onHand, q := r.batchOf(t, grn); onHand != 56 || q != 0 {
		t.Fatalf("after the return: on hand %d quarantined %d, want 56 and 0", onHand, q)
	}
	if got := r.get(t, "/bills/"+bill)["outstanding_paise"].(float64); got != 124000-56000 {
		t.Fatalf("outstanding after the note %v, want 68000", got)
	}
	// attack: free stock cannot go back (nothing is quarantined any more)
	if st, out = r.post(t, "/debit-notes", note); st != http.StatusConflict || codeOf(out) != "not_quarantined" {
		t.Fatalf("return of free stock: %d %v, want 409 not_quarantined", st, out)
	}
	if got := r.get(t, "/bills/"+bill)["debited_paise"].(float64); got != 56000 {
		t.Fatalf("a refused note still debited the bill: %v", got)
	}

	// the statement lists the three documents
	led, _ := r.get(t, "/suppliers/"+r.supplierID+"/ledger-entries")["items"].([]any)
	if len(led) != 3 {
		t.Fatalf("statement has %d rows, want 3 (a bill, a payment, a debit note): %v", len(led), led)
	}
}

func TestE2E_Purchase_PackingMaterialJobWorkAndITC04(t *testing.T) {
	r := newPurchaseRig(t)
	st, out := r.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton 10x10"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: intPtr(1200)})
	if st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, out)
	}
	mat, _ := out["id"].(string)
	if st, out = r.post(t, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 1000, Reason: "opening stock"}); st != http.StatusOK {
		t.Fatalf("opening stock: %d %v", st, out)
	}

	today := time.Now().UTC().Format(time.DateOnly)
	send := purchaseports.ChallanRequest{JobWorkerID: r.supplierID, ChallanDate: today, Purpose: "packing of LOT-1",
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: mat, QtySent: 400, ValuePaise: 80000}}}
	st, out = r.post(t, "/job-work-challans", send)
	if st != http.StatusCreated || out["number"] != "JW-0001" {
		t.Fatalf("send job work: %d %v", st, out)
	}
	challan, _ := out["id"].(string)
	if got := r.get(t, "/materials/"+mat)["quantity_on_hand"].(float64); got != 600 {
		t.Fatalf("material on hand %v, want 600", got)
	}
	// attack: more than is on hand
	send.Lines[0].QtySent = 601
	if st, out = r.post(t, "/job-work-challans", send); st != http.StatusConflict || codeOf(out) != "insufficient_material_stock" {
		t.Fatalf("send too much: %d %v, want 409 insufficient_material_stock", st, out)
	}

	// 30 come back, 350 are consumed: the balance with the job worker is 20
	rc := purchaseports.ChallanReceiptRequest{ReceivedOn: today, ChallanRef: "JWC-9", FGDescription: "Tab X 10s", FGQty: 350,
		Lines: []purchaseports.ChallanReceiptLineDto{{LineNo: 1, QtyReturned: 30, QtyConsumed: 350}}}
	if st, out = r.post(t, "/job-work-challans/"+challan+"/receipts", rc); st != http.StatusOK {
		t.Fatalf("receive back: %d %v", st, out)
	}
	if got := r.get(t, "/materials/"+mat)["quantity_on_hand"].(float64); got != 630 {
		t.Fatalf("material on hand %v, want 630 (only the returned part is stock again)", got)
	}
	bal, _ := r.get(t, "/job-work-balances")["items"].([]any)
	if len(bal) != 1 || bal[0].(map[string]any)["balance"].(float64) != 20 {
		t.Fatalf("balances: %v", bal)
	}
	rc.Lines[0].QtyReturned = 21
	rc.Lines[0].QtyConsumed = 0
	if st, out = r.post(t, "/job-work-challans/"+challan+"/receipts", rc); st != http.StatusConflict || codeOf(out) != "over_received" {
		t.Fatalf("over-receipt of job work: %d %v, want 409 over_received", st, out)
	}

	// the ITC-04 return of the period, as JSON and as CSV
	q := "?from=" + today + "&to=" + today
	itc := r.get(t, "/job-work-returns"+q)
	if sent, _ := itc["sent"].([]any); len(sent) != 1 || sent[0].(map[string]any)["uqc"] != "NOS" {
		t.Fatalf("ITC-04 table 4: %v", itc["sent"])
	}
	if rec, _ := itc["received"].([]any); len(rec) != 1 {
		t.Fatalf("ITC-04 table 5A: %v", itc["received"])
	}
	csv := r.f.authedJSON(t, http.MethodGet, purchaseBase+"/job-work-returns"+q+"&format=csv", r.tok, nil)
	if csv.status != http.StatusOK || !strings.HasPrefix(csv.header.Get("Content-Type"), "text/csv") || !strings.Contains(string(csv.body), "\n4,") || !strings.Contains(string(csv.body), "\n5A,") {
		t.Fatalf("ITC-04 csv: %d %q %s", csv.status, csv.header.Get("Content-Type"), csv.body)
	}
}

// ADR 0072 shape: a goods receipt is ONE transaction. On a pool of one connection a step that opened a
// transaction (or took a second connection) of its own would wait forever; this must complete.
func TestE2E_Purchase_GoodsReceiptAndDebitNote_CompleteOnAOneConnectionPool(t *testing.T) {
	r := newPurchaseRig(t)
	cfg := r.f.Pool.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("one-connection pool: %v", err)
	}
	t.Cleanup(one.Close)
	app := buildPurchaseApp(one, time.Now)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	exp := expiry.MonthEnd(time.Now().UTC().Year(), time.Now().UTC().Month()+18)
	got, err := app.Commands.PostGoodsReceipt.Handle(ctx, purchasecommand.PostGoodsReceiptCommand{TenantID: tenant.ID(r.reg.TenantID), Actor: membership.ID(r.reg.MembershipID),
		SupplierID: r.supplierID, SupplierRef: "INV-1C", ReceivedOn: time.Now().UTC(), Lines: []purchasecommand.ReceiptLine{{
			Kind: goodsreceipt.LineProduct, ItemID: r.productID, BatchNumber: "LOT-1C", MfgDate: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), ExpiryDate: exp,
			MRPPaise: 9000, RatePaise: 4000, ReceivedQty: 20}}})
	if err != nil {
		t.Fatalf("goods receipt on a one-connection pool: %v", err)
	}
	if _, onHand, _ := r.batchOf(t, got.ReceiptID.String()); onHand != 20 {
		t.Fatalf("on hand %d, want 20", onHand)
	}
	// a refusal gives the connection back too
	_, err = app.Commands.PostGoodsReceipt.Handle(ctx, purchasecommand.PostGoodsReceiptCommand{TenantID: tenant.ID(r.reg.TenantID), Actor: membership.ID(r.reg.MembershipID),
		SupplierID: ids.NewV7().String(), SupplierRef: "X", ReceivedOn: time.Now().UTC(), Lines: []purchasecommand.ReceiptLine{{Kind: goodsreceipt.LineProduct, ItemID: r.productID, ReceivedQty: 1}}})
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a receipt from an unknown supplier: %v, want a refusal (not a deadline)", err)
	}
}
