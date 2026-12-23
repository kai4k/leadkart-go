//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	purchasecompany "github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

const PurchaseBase = "/api/v1/purchase"

// purchaseRig is a company with a GSTIN in Karnataka (state 29), a product and a manufacturer in Maharashtra.
type PurchaseRig struct {
	F          HTTPFixture
	Tok        string
	Reg        RegisteredTenant
	ProductID  string
	SupplierID string
}

func NewPurchaseRig(t *testing.T) PurchaseRig {
	t.Helper()
	return PurchaseRigOn(t, NewHTTPFixture(t))
}

// purchaseRigOn is the rig on the fixture f (newPurchaseRig's own, or one served through main's public chain).
func PurchaseRigOn(t *testing.T, f HTTPFixture) PurchaseRig {
	t.Helper()
	reg := f.RegisterAndLogin(t, "purchase")
	r := PurchaseRig{F: f, Tok: reg.AccessToken, Reg: reg}
	StartPurchaseSagaStack(t, f.Pool) // Inventory answers the receipts and returns on the production outbox and router
	if x := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+reg.TenantID+"/statutory", r.Tok,
		map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F"}); x.Status != http.StatusOK {
		t.Fatalf("company statutory: %d %s", x.Status, x.Body)
	}
	rate := HTTPRate(t, f, r.Tok, 500) // GST 2.0: medicines at the 5% slab
	p := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", r.Tok, invports.CreateProductRequest{
		SKU: "PUR-001", Name: "Paracetamol 500", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: rate})
	if p.Status != http.StatusCreated {
		t.Fatalf("create product: %d %s", p.Status, p.Body)
	}
	r.ProductID, _ = InvObj(t, p.Body)["product_id"].(string)
	s := f.AuthedJSON(t, http.MethodPost, PurchaseBase+"/suppliers", r.Tok, purchaseports.SupplierRequest{
		Name: Ptr("Sun Remedies"), Kind: Ptr("manufacturer"), GSTIN: Ptr("27AAAPL1234C1Z5"), PaymentTermsDays: IntPtr(30),
		DrugLicence: Ptr("MH-21B-12345"), MfgLicence: Ptr("MFG/MH/77")})
	if s.Status != http.StatusCreated {
		t.Fatalf("create supplier: %d %s", s.Status, s.Body)
	}
	r.SupplierID, _ = InvObj(t, s.Body)["id"].(string)
	return r
}

func Ptr(s string) *string { return &s }

func IntPtr(n int) *int { return &n }

// purchaseDay is the company's business day now, by Purchase's one rule (company.BusinessDay): the day a write
// defaults to and judges "not after today" by. The purchase tests date their documents from it, never from the
// UTC date, which is the day before from 18:30 UTC.
func PurchaseDay() time.Time { return purchasecompany.BusinessDay(time.Now()) }

// purchaseToday is [purchaseDay] on the wire (YYYY-MM-DD).
func PurchaseToday() string { return PurchaseDay().Format(time.DateOnly) }

func (r PurchaseRig) Post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	return r.Send(t, http.MethodPost, path, body)
}

func (r PurchaseRig) Patch(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	return r.Send(t, http.MethodPatch, path, body)
}

func (r PurchaseRig) Send(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	x := r.F.AuthedJSON(t, method, PurchaseBase+path, r.Tok, body)
	var out map[string]any
	if len(x.Body) > 0 {
		if err := json.Unmarshal(x.Body, &out); err != nil {
			t.Fatalf("%s %s: undecodable answer %q: %v", method, path, x.Body, err)
		}
	}
	return x.Status, out
}

func (r PurchaseRig) Get(t *testing.T, path string) map[string]any {
	t.Helper()
	x := r.F.AuthedJSON(t, http.MethodGet, PurchaseBase+path, r.Tok, nil)
	if x.Status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, x.Status, x.Body)
	}
	return InvObj(t, x.Body)
}

// codeOf reads the problem code of an error body.
func CodeOf(out map[string]any) string {
	c, _ := out["error"].(string)
	return c
}

func (r PurchaseRig) PlacedOrder(t *testing.T) string {
	t.Helper()
	st, out := r.Post(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: r.SupplierID, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: r.ProductID, OrderedQty: 100, FreeQty: 10, RatePaise: 5000}}})
	if st != http.StatusCreated {
		t.Fatalf("create order: %d %v", st, out)
	}
	id, _ := out["id"].(string)
	if st, out = r.Post(t, "/orders/"+id+"/placements", nil); st != http.StatusOK {
		t.Fatalf("place order: %d %v", st, out)
	}
	return id
}

func (r PurchaseRig) Receipt(poID string, qty, free, rejected int64) purchaseports.GoodsReceiptRequest {
	exp := expiry.MonthEnd(PurchaseDay().Year(), PurchaseDay().Month()+18).Format(time.DateOnly)
	return purchaseports.GoodsReceiptRequest{SupplierID: r.SupplierID, PurchaseOrderID: poID, SupplierRef: "CH-1", ReceivedOn: PurchaseToday(),
		Lines: []purchaseports.ReceiptLineRequest{{Kind: "product", ItemID: r.ProductID, POLineNo: 1, BatchNumber: "LOT-1", MfgDate: "2026-01-15",
			ExpiryDate: exp, MRPPaise: 12000, ReceivedQty: qty, FreeQty: free, RejectedQty: rejected}}}
}

func (r PurchaseRig) BatchOf(t *testing.T, grnID string) (id string, onHand, quarantined int64) {
	t.Helper()
	// the stock comes in when Inventory has answered the receipt
	lines, _ := r.WaitStatus(t, "/goods-receipts/"+grnID, "received")["lines"].([]any)
	id, _ = lines[0].(map[string]any)["batch_id"].(string)
	b := r.F.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, r.Tok, nil)
	var dto invports.BatchDto
	if err := json.Unmarshal(b.Body, &dto); err != nil || b.Status != http.StatusOK {
		t.Fatalf("read batch: %d %s %v", b.Status, b.Body, err)
	}
	return id, dto.QuantityOnHand, dto.QuantityQuarantined
}

// wantPurchaseFieldError asserts 422 validation_failed with errors[key] = [code].
func WantPurchaseFieldError(t *testing.T, what string, st int, out map[string]any, key, code string) {
	t.Helper()
	errs, _ := out["errors"].(map[string]any)
	if got, _ := errs[key].([]any); st != http.StatusUnprocessableEntity || CodeOf(out) != "validation_failed" || len(got) != 1 || got[0] != code {
		t.Fatalf("%s: %d %v, want 422 validation_failed %s: [%s]", what, st, out, key, code)
	}
}
