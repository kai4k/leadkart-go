//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// persona creates a member of the rig's company in the named system role and logs it in.
func (r PurchaseRig) Persona(t *testing.T, prefix, roleName string) (CreatedMember, string) {
	t.Helper()
	m := r.F.CreateMember(t, r.Reg, prefix)
	r.F.AssignRole(t, r.Tok, m.MembershipID, r.F.RoleIDByName(t, r.Tok, roleName))
	return m, r.F.LoginToken(t, m.Email, m.Password)
}

func (r PurchaseRig) As(t *testing.T, tok, method, path string, body any) HttpResp {
	t.Helper()
	return r.F.AuthedJSON(t, method, PurchaseBase+path, tok, body)
}

func WantStatus(t *testing.T, what string, got HttpResp, status int, code string) {
	t.Helper()
	if got.Status != status {
		t.Fatalf("%s: %d %s, want %d %s", what, got.Status, got.Body, status, code)
	}
	if code != "" {
		if c, _ := InvObj(t, got.Body)["error"].(string); c != code {
			t.Fatalf("%s: code %q, want %q (%s)", what, c, code, got.Body)
		}
	}
}

// heldBill books goods in against an order and enters a bill 8% above the order's rate (held), entered by
// the given token; it returns the receipt and the bill.
func (r PurchaseRig) HeldBill(t *testing.T, enteredBy string) (grn, bill string) {
	t.Helper()
	po := r.PlacedOrder(t)
	rc := r.Receipt(po, 50, 0, 0)
	rc.SupplierRef = "CH-HELD"
	st, out := r.Post(t, "/goods-receipts", rc)
	if st != http.StatusCreated {
		t.Fatalf("receipt: %d %v", st, out)
	}
	grn, _ = out["id"].(string)
	r.WaitStatus(t, "/goods-receipts/"+grn, "received") // a pending receipt is not billable
	rate := int64(5400)
	// 10 x 54.00 = 540.00, IGST 5% = 27.00 (supplier 27, company 29)
	total := int64(54000 + 2700)
	b := r.As(t, enteredBy, http.MethodPost, "/bills", purchaseports.BillRequest{SupplierID: r.SupplierID, InvoiceNo: "HELD-1",
		BillDate: PurchaseToday(), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 10, RatePaise: &rate}}})
	WantStatus(t, "held bill", b, http.StatusCreated, "")
	bill, _ = InvObj(t, b.Body)["id"].(string)
	return grn, bill
}
