//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real adapters against a real Postgres; virtual time cannot
// model that.
//
// arch-test:raw-sql-reason — the proofs read the stock ledger and the document counters directly: no
// API lists the movements of a batch by reference, and none shows a counter.

// The Purchase module end to end on a real Postgres: a goods receipt moves the order at once and Inventory's
// stock in by event (the saga), a bill splits the GST, a payment settles named bills, a debit note sends
// quarantined stock back, and each attack (over-receipt, a bill entered twice, an over-application) writes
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
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasecompany "github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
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
	return purchaseRigOn(t, newE2EFixture(t))
}

// purchaseRigOn is the rig on the fixture f (newPurchaseRig's own, or one served through main's public chain).
func purchaseRigOn(t *testing.T, f e2eFixture) purchaseRig {
	t.Helper()
	reg := f.registerAndLogin(t, "purchase")
	r := purchaseRig{f: f, tok: reg.AccessToken, reg: reg}
	startPurchaseSagaStack(t, f.Pool) // Inventory answers the receipts and returns on the production outbox and router
	if x := f.authedJSON(t, http.MethodPatch, "/api/v1/tenants/"+reg.TenantID+"/statutory", r.tok,
		map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F"}); x.status != http.StatusOK {
		t.Fatalf("company statutory: %d %s", x.status, x.body)
	}
	rate := e2eRate(t, f, r.tok, 500) // GST 2.0: medicines at the 5% slab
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

// purchaseDay is the company's business day now, by Purchase's one rule (company.BusinessDay): the day a write
// defaults to and judges "not after today" by. The purchase tests date their documents from it, never from the
// UTC date, which is the day before from 18:30 UTC.
func purchaseDay() time.Time { return purchasecompany.BusinessDay(time.Now()) }

// purchaseToday is [purchaseDay] on the wire (YYYY-MM-DD).
func purchaseToday() string { return purchaseDay().Format(time.DateOnly) }

func (r purchaseRig) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	return r.send(t, http.MethodPost, path, body)
}

func (r purchaseRig) patch(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	return r.send(t, http.MethodPatch, path, body)
}

func (r purchaseRig) send(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	x := r.f.authedJSON(t, method, purchaseBase+path, r.tok, body)
	var out map[string]any
	if len(x.body) > 0 {
		if err := json.Unmarshal(x.body, &out); err != nil {
			t.Fatalf("%s %s: undecodable answer %q: %v", method, path, x.body, err)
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
	exp := expiry.MonthEnd(purchaseDay().Year(), purchaseDay().Month()+18).Format(time.DateOnly)
	return purchaseports.GoodsReceiptRequest{SupplierID: r.supplierID, PurchaseOrderID: poID, SupplierRef: "CH-1", ReceivedOn: purchaseToday(),
		Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: r.productID, POLineNo: 1, BatchNumber: "LOT-1", MfgDate: "2026-01-15",
			ExpiryDate: exp, MRPPaise: 12000, ReceivedQty: qty, FreeQty: free, RejectedQty: rejected}}}
}

func (r purchaseRig) batchOf(t *testing.T, grnID string) (id string, onHand, quarantined int64) {
	t.Helper()
	// the stock comes in when Inventory has answered the receipt
	lines, _ := r.waitStatus(t, "/goods-receipts/"+grnID, "received")["lines"].([]any)
	id, _ = lines[0].(map[string]any)["batch_id"].(string)
	b := r.f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, r.tok, nil)
	var dto invports.BatchDto
	if err := json.Unmarshal(b.body, &dto); err != nil || b.status != http.StatusOK {
		t.Fatalf("read batch: %d %s %v", b.status, b.body, err)
	}
	return id, dto.QuantityOnHand, dto.QuantityQuarantined
}

func TestE2E_Purchase_OrderToPaymentAndReturn(t *testing.T) {
	t.Parallel()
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

	// attack: the same delivery booked again (the godown and the purchase team both book CH-1)
	if st, out = r.post(t, "/goods-receipts", r.receipt(po, 10, 0, 0)); st != http.StatusConflict || codeOf(out) != "duplicate_receipt" || out["existing_number"] != "GRN-0001" {
		t.Fatalf("duplicate receipt: %d %v, want 409 duplicate_receipt naming GRN-0001", st, out)
	}
	// attack: an over-receipt (60 + 45 accepted > 100 ordered) writes nothing
	over := r.receipt(po, 45, 0, 0)
	over.SupplierRef = "CH-3"
	if st, out = r.post(t, "/goods-receipts", over); st != http.StatusConflict || codeOf(out) != "over_receipt" {
		t.Fatalf("over-receipt: %d %v, want 409 over_receipt", st, out)
	}
	// attack: free units booked as paid ones (40 more accepted than ordered, carried by the scheme) are refused
	freeAsPaid := r.receipt(po, 41, 0, 0)
	freeAsPaid.SupplierRef = "CH-4"
	if st, out = r.post(t, "/goods-receipts", freeAsPaid); st != http.StatusConflict || codeOf(out) != "over_receipt" {
		t.Fatalf("free units as paid: %d %v, want 409 over_receipt", st, out)
	}
	// a manufacture date after today is refused by the batch rule (422, never a 500)
	future := r.receipt(po, 1, 0, 0)
	future.SupplierRef, future.Lines[0].BatchNumber = "CH-5", "LOT-FUTURE"
	future.Lines[0].MfgDate = purchaseDay().AddDate(0, 1, 0).Format(time.DateOnly)
	if st, out = r.post(t, "/goods-receipts", future); st != http.StatusUnprocessableEntity || codeOf(out) != "invalid_batch" {
		t.Fatalf("future mfg: %d %v, want 422 invalid_batch", st, out)
	}
	if _, onHand, _ = r.batchOf(t, grn); onHand != 66 {
		t.Fatalf("a refused receipt moved stock to %d", onHand)
	}
	// the batch number names ONE batch: another expiry is refused, not merged
	bad := r.receipt(po, 1, 0, 0)
	bad.SupplierRef = "CH-2"
	bad.Lines[0].ExpiryDate = expiry.MonthEnd(purchaseDay().Year()+3, 1).Format(time.DateOnly)
	if st, out = r.post(t, "/goods-receipts", bad); st != http.StatusConflict || codeOf(out) != "batch_mismatch" {
		t.Fatalf("batch mismatch: %d %v, want 409 batch_mismatch", st, out)
	}

	// the bill: 40 units, inter-state (supplier 27, company 29) so IGST; 40 x 50.00 + 5% = 2,100.00
	invoiceTotal := int64(210000)
	billReq := purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/0042", BillDate: purchaseToday(),
		InvoiceTotalPaise: &invoiceTotal, Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}}
	// attack: an invoice total more than a rupee off the lines is refused with both numbers
	wrong := billReq
	wrongTotal := int64(211000)
	wrong.InvoiceTotalPaise = &wrongTotal
	if st, out = r.post(t, "/bills", wrong); st != http.StatusUnprocessableEntity || codeOf(out) != "invoice_total_mismatch" ||
		out["invoice_total_paise"].(float64) != 211000 || out["computed_total_paise"].(float64) != 210000 ||
		out["tolerance_paise"].(float64) != 100 { // PUR-M4: the company's tolerance (the policy default) is named

		t.Fatalf("invoice total mismatch: %d %v", st, out)
	}
	st, out = r.post(t, "/bills", billReq)
	if st != http.StatusCreated || out["number"] != "PB-0001" {
		t.Fatalf("post bill: %d %v", st, out)
	}
	bill, _ := out["id"].(string)
	// the receipt names the bill that covers it (bill_receipts, written with the bill)
	if covering, _ := r.get(t, "/goods-receipts/"+grn)["bills"].([]any); len(covering) != 1 ||
		covering[0].(map[string]any)["id"] != bill {
		t.Fatalf("receipt bills %v, want the one bill %s", covering, bill)
	}
	b := r.get(t, "/bills/"+bill)
	if b["igst_paise"].(float64) != 10000 || b["cgst_paise"].(float64) != 0 || b["total_paise"].(float64) != 210000 {
		t.Fatalf("bill tax: %v", b)
	}
	// attack: the same invoice again, however it is typed
	again := billReq
	again.InvoiceNo = "inv-0042"
	if st, out = r.post(t, "/bills", again); st != http.StatusConflict || codeOf(out) != "duplicate_bill" {
		t.Fatalf("duplicate bill: %d %v, want 409 duplicate_bill", st, out)
	}
	// attack: billing more than was received and not yet billed
	overTotal := int64(21*5000 + 21*250)
	overBill := purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/0043", BillDate: billReq.BillDate, InvoiceTotalPaise: &overTotal,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 21}}}
	if st, out = r.post(t, "/bills", overBill); st != http.StatusConflict || codeOf(out) != "over_billed" {
		t.Fatalf("over-billing: %d %v, want 409 over_billed", st, out)
	}

	// the payment settles the bill by name (a credit application from it); an over-application writes nothing
	payment := func(amount, applied int64) purchaseports.PaymentRequest {
		return purchaseports.PaymentRequest{SupplierID: r.supplierID, AmountPaise: amount, Method: "neft", Reference: "UTR1", PaidOn: billReq.BillDate,
			Applications: []purchaseports.ApplicationLineDto{{TargetKind: "bill", TargetID: bill, AmountPaise: applied}}}
	}
	st, out = r.post(t, "/payments", payment(300000, 210001))
	if errs, _ := out["errors"].(map[string]any); st != http.StatusConflict || codeOf(out) != "exceeds_outstanding" || errs["applications[0].amount_paise"] == nil {
		t.Fatalf("over-application: %d %v, want 409 exceeds_outstanding naming applications[0].amount_paise", st, out)
	}
	if got := r.get(t, "/bills/"+bill)["outstanding_paise"].(float64); got != 210000 {
		t.Fatalf("a refused payment changed the bill to %v", got)
	}
	if st, out = r.post(t, "/payments", payment(250000, 100000)); st != http.StatusCreated || out["number"] != "PAY-0001" {
		t.Fatalf("pay: %d %v", st, out)
	}
	if got := r.get(t, "/bills/"+bill)["outstanding_paise"].(float64); got != 110000 {
		t.Fatalf("outstanding %v, want 110000", got)
	}
	if sup := r.get(t, "/suppliers/"+r.supplierID); sup["outstanding_paise"].(float64) != 110000 || sup["on_account_paise"].(float64) != 150000 {
		t.Fatalf("supplier balance: %v", sup)
	}
	// payables ageing: the bill is due in 30 days, so it is not yet due
	if ag := r.get(t, "/payables/ageing-buckets"); ag["not_due"].(map[string]any)["amount_paise"].(float64) != 110000 {
		t.Fatalf("ageing: %v", ag)
	}

	// the return: 10 units are set apart in Inventory, then go back on a debit note that lowers the bill
	mv := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.tok, invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"})
	if mv.status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.status, mv.body)
	}
	// the server stamps rate, HSN and GST from the receipt line the batch came in on (PUR-I6)
	note := purchaseports.DebitNoteRequest{SupplierID: r.supplierID, BillID: bill, Reason: "expired", Lines: []purchaseports.DebitNoteLineRequest{
		{ProductID: r.productID, BatchID: batchID, Qty: 10}}}
	if st, out = r.post(t, "/debit-notes", note); st != http.StatusCreated || out["number"] != "DN-0001" {
		t.Fatalf("debit note: %d %v", st, out)
	}
	noteID, _ := out["id"].(string)
	r.waitStatus(t, "/debit-notes/"+noteID, "issued")
	if _, onHand, q := r.batchOf(t, grn); onHand != 56 || q != 0 {
		t.Fatalf("after the return: on hand %d quarantined %d, want 56 and 0", onHand, q)
	}
	// the note is 10 x 50.00 + 5% = 525.00
	if got := r.get(t, "/bills/"+bill)["outstanding_paise"].(float64); got != 110000-52500 {
		t.Fatalf("outstanding after the note %v, want 57500", got)
	}
	// attack: free stock cannot go back (nothing is quarantined any more)
	if st, out = r.post(t, "/debit-notes", note); st != http.StatusConflict || codeOf(out) != "not_quarantined" {
		t.Fatalf("return of free stock: %d %v, want 409 not_quarantined", st, out)
	}
	if got := r.get(t, "/bills/"+bill)["debited_paise"].(float64); got != 52500 {
		t.Fatalf("a refused note still debited the bill: %v", got)
	}

	// the statement lists the three documents
	led, _ := r.get(t, "/suppliers/"+r.supplierID+"/ledger-entries")["items"].([]any)
	if len(led) != 3 {
		t.Fatalf("statement has %d rows, want 3 (a bill, a payment, a debit note): %v", len(led), led)
	}

	// PUR-I21: the reorder suggestions answer (the product has no reorder level here: nothing to order)
	if items, ok := r.get(t, "/reorder-suggestions")["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("reorder suggestions: %v", items)
	}
}

func TestE2E_Purchase_PackingMaterialJobWorkAndITC04(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	st, out := r.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton 10x10"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: intPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, out)
	}
	mat, _ := out["id"].(string)
	// GST 2.0: a retired slab (12%) is refused on the material master
	if st, out := r.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton old"), Unit: ptr("nos"), GSTRateBps: intPtr(1200)}); st != http.StatusUnprocessableEntity {
		t.Fatalf("a material at 12%%: %d %v, want 422", st, out)
	}
	if st, out = r.post(t, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 1000, Reason: "opening stock"}); st != http.StatusOK {
		t.Fatalf("opening stock: %d %v", st, out)
	}

	today := purchaseToday()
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
	if sent, _ := itc["sent"].([]any); sent[0].(map[string]any)["igst_rate_bps"].(float64) != 1800 {
		t.Fatalf("ITC-04 table 4 rates: %v", sent[0])
	}
	csv := r.f.authedJSON(t, http.MethodGet, purchaseBase+"/job-work-returns/export"+q+"&table=4", r.tok, nil)
	if csv.status != http.StatusOK || !strings.HasPrefix(csv.header.Get("Content-Type"), "text/csv") ||
		!strings.HasPrefix(string(csv.body), "GSTIN of Job Worker,") || !strings.Contains(string(csv.body), "800.00") {
		t.Fatalf("ITC-04 csv table 4: %d %q %s", csv.status, csv.header.Get("Content-Type"), csv.body)
	}
	if no := r.f.authedJSON(t, http.MethodGet, purchaseBase+"/job-work-returns/export"+q, r.tok, nil); no.status != http.StatusBadRequest {
		t.Fatalf("a csv export without its table: %d", no.status)
	}
}

// PUR-I24: every purchase list takes `q`: a document number of its kind or the start of a supplier's
// name, any case; a name no supplier starts with is an empty page, never the whole list.
func TestE2E_Purchase_ListSearch(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	po := r.placedOrder(t)
	st, out := r.post(t, "/goods-receipts", r.receipt(po, 10, 0, 0))
	if st != http.StatusCreated {
		t.Fatalf("post receipt: %d %v", st, out)
	}
	count := func(path string) int {
		t.Helper()
		items, _ := r.get(t, path)["items"].([]any)
		return len(items)
	}
	for path, want := range map[string]int{
		"/orders?q=sun":            1, // Sun Remedies
		"/orders?q=SUN%20RE":       1,
		"/orders?q=PO-0001":        1,
		"/orders?q=po1":            1,
		"/orders?q=PO-0002":        0,
		"/orders?q=remedies":       0, // starts with, like the customer search
		"/orders?q=zz":             0,
		"/goods-receipts?q=sun":    1,
		"/goods-receipts?q=GRN-1":  1,
		"/goods-receipts?q=zz":     0,
		"/bills?q=sun":             0, // no bill yet
		"/debit-notes?q=sun":       0,
		"/job-work-challans?q=sun": 0,
		"/suppliers?q=sun":         1,
		"/suppliers?q=zz":          0,
	} {
		if got := count(path); got != want {
			t.Errorf("GET %s: %d rows, want %d", path, got, want)
		}
	}
	for path, code := range map[string]string{
		"/orders?q=s": "search_query_too_short",
		"/suppliers?q=" + strings.Repeat("x", 101): "search_query_too_long",
	} {
		x := r.f.authedJSON(t, http.MethodGet, purchaseBase+path, r.tok, nil)
		var p map[string]any
		if err := json.Unmarshal(x.body, &p); err != nil || x.status != http.StatusBadRequest || codeOf(p) != code {
			t.Errorf("GET %s: %d %s, want 400 %s", path, x.status, x.body, code)
		}
	}
}

// A goods receipt settles as a saga (ADR 0086): each step commits on its own. On a pool of one connection a step that opened a
// transaction (or took a second connection) of its own would wait forever; this must complete.
func TestE2E_Purchase_GoodsReceiptAndDebitNote_SettleOnAOneConnectionPool(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	cfg := r.f.Pool.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("one-connection pool: %v", err)
	}
	t.Cleanup(one.Close)
	app := wirePurchase(depsOf(one, time.Now))

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	exp := expiry.MonthEnd(purchaseDay().Year(), purchaseDay().Month()+18)
	got, err := app.Commands.PostGoodsReceipt.Handle(ctx, purchasecommand.PostGoodsReceiptCommand{TenantID: tenant.ID(r.reg.TenantID), Actor: membership.ID(r.reg.MembershipID),
		SupplierID: r.supplierID, SupplierRef: "INV-1C", ReceivedOn: purchaseDay(), Lines: []purchasecommand.ReceiptLine{{
			Kind: goodsreceipt.LineProduct, ItemID: r.productID, BatchNumber: "LOT-1C", MfgDate: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), ExpiryDate: exp,
			MRPPaise: 9000, RatePaise: 4000, ReceivedQty: 20}}})
	if err != nil {
		t.Fatalf("goods receipt on a one-connection pool: %v", err)
	}
	if got.Status != goodsreceipt.StatusPending {
		t.Fatalf("status %s, want pending", got.Status)
	}
	// the answer settles it on the same one-connection pool: a refusal fails the receipt, and the order lock and the
	// receipt row are taken in one transaction on the one connection
	stack.pause()
	failed, err := app.Commands.PostGoodsReceipt.Handle(ctx, purchasecommand.PostGoodsReceiptCommand{TenantID: tenant.ID(r.reg.TenantID), Actor: membership.ID(r.reg.MembershipID),
		SupplierID: r.supplierID, SupplierRef: "INV-2C", ReceivedOn: purchaseDay(), Lines: []purchasecommand.ReceiptLine{{
			Kind: goodsreceipt.LineProduct, ItemID: r.productID, BatchNumber: "LOT-2C", MfgDate: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), ExpiryDate: exp,
			MRPPaise: 9000, RatePaise: 4000, ReceivedQty: 5}}})
	if err != nil {
		t.Fatalf("second receipt on a one-connection pool: %v", err)
	}
	oneTx := pg.NewTransactor(one)
	fail := purchasecommand.NewFailReceiptHandler(oneTx, purchaseadapters.NewGoodsReceiptRepository(one, oneTx), purchaseadapters.NewPurchaseOrderRepository(one, oneTx), time.Now)
	if err := fail.Handle(ctx, purchasecommand.FailReceiptCommand{TenantID: tenant.ID(r.reg.TenantID), ReceiptID: failed.ReceiptID,
		Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureBatchExpired, LineNo: 1}}); err != nil {
		t.Fatalf("fail a receipt on a one-connection pool: %v", err)
	}
	if got := r.get(t, "/goods-receipts/"+failed.ReceiptID.String())["status"]; got != "failed" {
		t.Fatalf("status %v, want failed", got)
	}
	stack.resume()
	if _, onHand, _ := r.batchOf(t, got.ReceiptID.String()); onHand != 20 {
		t.Fatalf("on hand %d, want 20", onHand)
	}
	// a goods return on the one connection: the quarantine read runs before the transaction, never inside it
	batchID, _, _ := r.batchOf(t, got.ReceiptID.String())
	total := int64(84000) // 20 x 40.00 + 5% IGST
	st, out := r.post(t, "/bills", purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/1C", BillDate: purchaseToday(),
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: got.ReceiptID.String(), GRNLineNo: 1, Qty: 20}}})
	if st != http.StatusCreated {
		t.Fatalf("post bill: %d %v", st, out)
	}
	billID, _ := out["id"].(string)
	if mv := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 5, Reason: "damaged"}); mv.status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.status, mv.body)
	}
	note, err := app.Commands.IssueDebitNote.Handle(ctx, purchasecommand.IssueDebitNoteCommand{TenantID: tenant.ID(r.reg.TenantID), Actor: membership.ID(r.reg.MembershipID),
		SupplierID: r.supplierID, BillID: billID, Reason: debitnote.ReasonDamaged, Lines: []purchasecommand.DebitNoteLine{{ProductID: r.productID, BatchID: batchID, Qty: 5}}})
	if err != nil || note.Status != debitnote.StatusPending {
		t.Fatalf("debit note on a one-connection pool: %+v %v", note, err)
	}
	r.waitStatus(t, "/debit-notes/"+note.NoteID.String(), "issued")
	// a refusal gives the connection back too
	_, err = app.Commands.PostGoodsReceipt.Handle(ctx, purchasecommand.PostGoodsReceiptCommand{TenantID: tenant.ID(r.reg.TenantID), Actor: membership.ID(r.reg.MembershipID),
		SupplierID: ids.NewV7().String(), SupplierRef: "X", ReceivedOn: purchaseDay(), Lines: []purchasecommand.ReceiptLine{{Kind: goodsreceipt.LineProduct, ItemID: r.productID, ReceivedQty: 1}}})
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a receipt from an unknown supplier: %v, want a refusal (not a deadline)", err)
	}
}

// A receipt line carries the maker printed on a new batch (controller ruling 3, option c): a trader's
// line names it, a trader's line without the licence (or over its limit) is refused on that line, a
// packing supplier is neither ordered nor delivers a medicine, and a supplier made without a licence its
// kind needs is refused on that licence. Each refusal writes nothing.
func TestE2E_Purchase_ATradersReceiptCarriesThePrintedMaker(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	newSupplier := func(name, kind, drugLicence string) string {
		t.Helper()
		req := purchaseports.SupplierRequest{Name: ptr(name), Kind: ptr(kind), StateCode: ptr("27"), PaymentTermsDays: intPtr(30)}
		if drugLicence != "" {
			req.DrugLicence = ptr(drugLicence)
		}
		st, out := r.post(t, "/suppliers", req)
		if st != http.StatusCreated {
			t.Fatalf("create %s supplier: %d %v", kind, st, out)
		}
		id, _ := out["id"].(string)
		return id
	}
	direct := func(supplierID, ref string, line func(*purchaseports.ReceiptLineRequest)) purchaseports.GoodsReceiptRequest {
		req := r.receipt("", 10, 0, 0)
		req.SupplierID, req.SupplierRef = supplierID, ref
		req.Lines[0].POLineNo, req.Lines[0].RatePaise, req.Lines[0].BatchNumber = 0, 4000, "LOT-"+ref
		line(&req.Lines[0])
		return req
	}
	trader := newSupplier("Trade House", "supplier", "MH-W-20B-54321")

	// a trader's new batch without its manufacturing licence: 422 on the line's member
	st, out := r.post(t, "/goods-receipts", direct(trader, "T-1", func(l *purchaseports.ReceiptLineRequest) { l.ManufacturerName = "Cipla Ltd" }))
	wantPurchaseFieldError(t, "a trader's line without the licence", st, out, "lines[0].manufacturing_licence_number", "required")
	// the product names no manufacturer, so a line without the name is refused on the name
	st, out = r.post(t, "/goods-receipts", direct(trader, "T-2", func(l *purchaseports.ReceiptLineRequest) { l.ManufacturingLicenceNumber = "MFG/GJ/777" }))
	wantPurchaseFieldError(t, "a trader's line without the maker's name", st, out, "lines[0].manufacturer_name", "required")
	// the maker is bounded as the batch column, answered on the line (never a bare invalid_batch)
	st, out = r.post(t, "/goods-receipts", direct(trader, "T-4", func(l *purchaseports.ReceiptLineRequest) {
		l.ManufacturerName, l.ManufacturingLicenceNumber = "Cipla Ltd", strings.Repeat("L", 101)
	}))
	wantPurchaseFieldError(t, "an over-long licence", st, out, "lines[0].manufacturing_licence_number", "too_long")

	// the line's maker is stamped on the new batch
	st, out = r.post(t, "/goods-receipts", direct(trader, "T-3", func(l *purchaseports.ReceiptLineRequest) {
		l.ManufacturerName, l.ManufacturingLicenceNumber = "Cipla Ltd", "MFG/GJ/777"
	}))
	if st != http.StatusCreated {
		t.Fatalf("a trader's receipt with the maker: %d %v", st, out)
	}
	grn, _ := out["id"].(string)
	batchID, _, _ := r.batchOf(t, grn)
	b := r.f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, r.tok, nil)
	var dto invports.BatchDto
	if err := json.Unmarshal(b.body, &dto); err != nil || dto.ManufacturerName == nil || *dto.ManufacturerName != "Cipla Ltd" ||
		dto.ManufacturingLicenceNumber == nil || *dto.ManufacturingLicenceNumber != "MFG/GJ/777" {
		t.Fatalf("batch maker %s (%v), want Cipla Ltd / MFG/GJ/777", b.body, err)
	}

	// a packing supplier delivers no medicine: refused on the line's item, received or ordered
	packing := newSupplier("Carton Co", "packing", "")
	st, out = r.post(t, "/goods-receipts", direct(packing, "P-1", func(*purchaseports.ReceiptLineRequest) {}))
	wantPurchaseFieldError(t, "a packing supplier's medicine received", st, out, "lines[0].item_id", "supplier_kind_cannot_supply_medicine")
	st, out = r.post(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: packing, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: r.productID, OrderedQty: 10, RatePaise: 4000}}})
	wantPurchaseFieldError(t, "a packing supplier's medicine ordered", st, out, "lines[0].item_id", "supplier_kind_cannot_supply_medicine")

	// a supplier made by hand without a licence its kind needs is refused on each missing licence
	st, out = r.post(t, "/suppliers", purchaseports.SupplierRequest{Name: ptr("Medisun Labs"), Kind: ptr("manufacturer"), StateCode: ptr("27"),
		PaymentTermsDays: intPtr(30), DrugLicence: ptr("MH-W-20B-77777")})
	wantPurchaseFieldError(t, "a manufacturer without its manufacturing licence", st, out, "mfg_licence", "licence_required")
	if items, _ := r.get(t, "/goods-receipts")["items"].([]any); len(items) != 1 {
		t.Fatalf("receipts %d, want only the accepted one", len(items))
	}
}

// Final review M12 (T3 R3-m1): the supplier-kind rules hold on the edits too, not only on create and
// receive. A supplier changed by hand to a kind that needs a licence it lacks is refused on that licence;
// a purchase order edited to a packing supplier, or placed after its supplier became one, is refused on
// the medicine line.
func TestE2E_Purchase_TheSupplierKindRulesHoldOnEveryEdit(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	created := func(what string, st int, out map[string]any) string {
		t.Helper()
		if st != http.StatusCreated {
			t.Fatalf("%s: %d %v", what, st, out)
		}
		id, _ := out["id"].(string)
		return id
	}
	st, out := r.post(t, "/suppliers", purchaseports.SupplierRequest{Name: ptr("Trade House"), Kind: ptr("supplier"),
		StateCode: ptr("27"), PaymentTermsDays: intPtr(30), DrugLicence: ptr("MH-W-20B-54321")})
	trader := created("a trader", st, out)
	st, out = r.post(t, "/suppliers", purchaseports.SupplierRequest{Name: ptr("Carton Co"), Kind: ptr("packing"),
		StateCode: ptr("27"), PaymentTermsDays: intPtr(30)})
	packing := created("a packing supplier", st, out)

	// the supplier PATCH: a trader made a manufacturer needs its manufacturing licence
	st, out = r.patch(t, "/suppliers/"+trader, purchaseports.SupplierRequest{Kind: ptr("manufacturer")})
	wantPurchaseFieldError(t, "a trader made a manufacturer without its licence", st, out, "mfg_licence", "licence_required")

	// the purchase order edit: a medicine order moved to the packing supplier
	order := func() purchaseports.PurchaseOrderRequest {
		return purchaseports.PurchaseOrderRequest{SupplierID: trader, Lines: []purchaseports.POLineRequest{
			{Kind: "product", ItemID: r.productID, OrderedQty: 10, RatePaise: 4000}}}
	}
	st, out = r.post(t, "/orders", order())
	draft := created("a draft order", st, out)
	moved := order()
	moved.SupplierID = packing
	st, out = r.patch(t, "/orders/"+draft, moved)
	wantPurchaseFieldError(t, "a medicine order moved to a packing supplier", st, out, "lines[0].item_id", "supplier_kind_cannot_supply_medicine")

	// the placement: the order's supplier became a packing supplier after the draft
	st, out = r.patch(t, "/suppliers/"+trader, purchaseports.SupplierRequest{Kind: ptr("packing")})
	if st != http.StatusOK {
		t.Fatalf("the trader made a packing supplier: %d %v", st, out)
	}
	st, out = r.post(t, "/orders/"+draft+"/placements", nil)
	wantPurchaseFieldError(t, "placing a medicine order with a packing supplier", st, out, "lines[0].item_id", "supplier_kind_cannot_supply_medicine")
	if o := r.get(t, "/orders/"+draft); o["state"] != "draft" {
		t.Fatalf("the refused order is %v, want still a draft", o["state"])
	}
}

// Body ids are read the same way on every purchase write (BFF 5ad): an upper-case UUID names the same record on
// an order, a receipt, a bill, a debit note and a job-work challan, and one that is no UUID is 422
// validation_failed naming its field (lines[i].<field> for a line), nothing written.
func TestE2E_Purchase_BodyIDsAreCanonical(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	up := strings.ToUpper
	supplier, product := up(r.supplierID), up(r.productID)

	st, out := r.post(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: supplier, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: product, OrderedQty: 20, RatePaise: 5000}}})
	if st != http.StatusCreated {
		t.Fatalf("order with upper-case ids: %d %v", st, out)
	}
	po, _ := out["id"].(string)
	if order := r.get(t, "/orders/"+po); order["supplier_id"] != r.supplierID {
		t.Fatalf("order supplier %v, want %s", order["supplier_id"], r.supplierID)
	}
	if st, out = r.post(t, "/orders/"+po+"/placements", nil); st != http.StatusOK {
		t.Fatalf("place order: %d %v", st, out)
	}

	// a receipt against the order: the order's supplier and line item compare equal to the upper-case ones
	receipt := r.receipt(up(po), 20, 0, 0)
	receipt.SupplierID, receipt.Lines[0].ItemID = supplier, product
	if st, out = r.post(t, "/goods-receipts", receipt); st != http.StatusCreated {
		t.Fatalf("receipt with upper-case ids: %d %v", st, out)
	}
	grn, _ := out["id"].(string)
	batchID, _, _ := r.batchOf(t, grn)

	// a bill of the receipt (20 x 50.00 + 5% IGST = 1,050.00)
	total := int64(105000)
	if st, out = r.post(t, "/bills", purchaseports.BillRequest{SupplierID: supplier, InvoiceNo: "INV/ID-1", BillDate: receipt.ReceivedOn,
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: up(grn), GRNLineNo: 1, Qty: 20}}}); st != http.StatusCreated {
		t.Fatalf("bill with upper-case ids: %d %v", st, out)
	}
	bill, _ := out["id"].(string)

	// a debit note naming the bill, the product and a quarantined batch
	if mv := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 2, Reason: "broken seal"}); mv.status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.status, mv.body)
	}
	if st, out = r.post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: supplier, BillID: up(bill), Reason: "damaged",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: product, BatchID: up(batchID), Qty: 2}}}); st != http.StatusCreated {
		t.Fatalf("debit note with upper-case ids: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	if got := r.waitStatus(t, "/debit-notes/"+note, "issued"); got["bill_id"] != bill || got["supplier_id"] != r.supplierID {
		t.Fatalf("debit note names bill %v supplier %v, want %s and %s", got["bill_id"], got["supplier_id"], bill, r.supplierID)
	}

	// a job-work challan to the supplier of a packing material
	if st, out = r.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton 5x5"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: intPtr(1800)}); st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, out)
	}
	mat, _ := out["id"].(string)
	if st, out = r.post(t, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 100, Reason: "opening stock"}); st != http.StatusOK {
		t.Fatalf("opening stock: %d %v", st, out)
	}
	if st, out = r.post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: supplier, ChallanDate: receipt.ReceivedOn, Purpose: "packing",
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: up(mat), QtySent: 10, ValuePaise: 1000}}}); st != http.StatusCreated {
		t.Fatalf("challan with upper-case ids: %d %v", st, out)
	}
	challan, _ := out["id"].(string)

	// a malformed id: 422 on its field, before anything is written
	day := receipt.ReceivedOn
	poLine := func(item string) []purchaseports.POLineRequest {
		return []purchaseports.POLineRequest{{Kind: "product", ItemID: item, OrderedQty: 1, RatePaise: 100}}
	}
	badReceipt := func(edit func(*purchaseports.GoodsReceiptRequest)) purchaseports.GoodsReceiptRequest {
		req := r.receipt(po, 1, 0, 0)
		edit(&req)
		return req
	}
	billLines := []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 1}}
	for _, tc := range []struct {
		path, field string
		body        any
	}{
		{"/orders", "supplier_id", purchaseports.PurchaseOrderRequest{SupplierID: "not-a-uuid", Lines: poLine(r.productID)}},
		{"/orders", "lines[0].item_id", purchaseports.PurchaseOrderRequest{SupplierID: r.supplierID, Lines: poLine("x")}},
		{"/goods-receipts", "supplier_id", badReceipt(func(g *purchaseports.GoodsReceiptRequest) { g.SupplierID = "x" })},
		{"/goods-receipts", "purchase_order_id", badReceipt(func(g *purchaseports.GoodsReceiptRequest) { g.PurchaseOrderID = "x" })},
		{"/goods-receipts", "lines[0].item_id", badReceipt(func(g *purchaseports.GoodsReceiptRequest) { g.Lines[0].ItemID = "x" })},
		{"/bills", "supplier_id", purchaseports.BillRequest{SupplierID: "x", InvoiceNo: "INV/ID-2", BillDate: day, InvoiceTotalPaise: &total, Lines: billLines}},
		{"/bills", "lines[0].grn_id", purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/ID-2", BillDate: day, InvoiceTotalPaise: &total,
			Lines: []purchaseports.BillLineRequest{{GRNID: "x", GRNLineNo: 1, Qty: 1}}}},
		{"/debit-notes", "supplier_id", purchaseports.DebitNoteRequest{SupplierID: "x", Reason: "damaged",
			Lines: []purchaseports.DebitNoteLineRequest{{BatchID: batchID, Qty: 1}}}},
		{"/debit-notes", "bill_id", purchaseports.DebitNoteRequest{SupplierID: r.supplierID, BillID: "x", Reason: "short",
			Lines: []purchaseports.DebitNoteLineRequest{{BillLineNo: 1, Qty: 1}}}},
		{"/debit-notes", "lines[0].batch_id", purchaseports.DebitNoteRequest{SupplierID: r.supplierID, Reason: "damaged",
			Lines: []purchaseports.DebitNoteLineRequest{{BatchID: "x", Qty: 1}}}},
		{"/debit-notes", "lines[0].product_id", purchaseports.DebitNoteRequest{SupplierID: r.supplierID, Reason: "damaged",
			Lines: []purchaseports.DebitNoteLineRequest{{BatchID: batchID, ProductID: "x", Qty: 1}}}},
		{"/job-work-challans", "job_worker_id", purchaseports.ChallanRequest{JobWorkerID: "x", ChallanDate: day, Purpose: "packing",
			Lines: []purchaseports.ChallanLineRequest{{MaterialID: mat, QtySent: 1, ValuePaise: 100}}}},
		{"/job-work-challans", "lines[0].material_id", purchaseports.ChallanRequest{JobWorkerID: r.supplierID, ChallanDate: day, Purpose: "packing",
			Lines: []purchaseports.ChallanLineRequest{{MaterialID: "x", QtySent: 1, ValuePaise: 100}}}},
		{"/job-work-challans/" + challan + "/receipts", "grn_id", purchaseports.ChallanReceiptRequest{ReceivedOn: day, ChallanRef: "JWC-1",
			FGDescription: "Tab X", FGQty: 1, GRNID: "x", Lines: []purchaseports.ChallanReceiptLineDto{{LineNo: 1, QtyReturned: 1}}}},
	} {
		st, out := r.post(t, tc.path, tc.body)
		wantPurchaseFieldError(t, "POST "+tc.path+" with a malformed "+tc.field, st, out, tc.field, "invalid_id")
	}
	for _, list := range []string{"/orders", "/goods-receipts", "/bills", "/debit-notes", "/job-work-challans"} {
		if items, _ := r.get(t, list)["items"].([]any); len(items) != 1 {
			t.Fatalf("GET %s: %d documents, want only the one with upper-case ids", list, len(items))
		}
	}
}

// wantPurchaseFieldError asserts 422 validation_failed with errors[key] = [code].
func wantPurchaseFieldError(t *testing.T, what string, st int, out map[string]any, key, code string) {
	t.Helper()
	errs, _ := out["errors"].(map[string]any)
	if got, _ := errs[key].([]any); st != http.StatusUnprocessableEntity || codeOf(out) != "validation_failed" || len(got) != 1 || got[0] != code {
		t.Fatalf("%s: %d %v, want 422 validation_failed %s: [%s]", what, st, out, key, code)
	}
}
