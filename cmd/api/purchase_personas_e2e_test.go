//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes against a real Postgres; virtual time cannot
// model that.

// The Purchase permission and isolation rules end to end (PUR-I11): each seeded persona is gated the way
// its role says (the godown books goods in against an order but not without one and reads no money,
// accounts cannot release a bill it may enter, the maker of a bill never releases it), a writer who may
// not read answers 204 (ADR 0074), and another company's bill, receipt and challan are 404 to read and
// to write.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// persona creates a member of the rig's company in the named system role and logs it in.
func (r purchaseRig) persona(t *testing.T, prefix, roleName string) (createdMember, string) {
	t.Helper()
	m := r.f.createMember(t, r.reg, prefix)
	r.f.assignRole(t, r.tok, m.membershipID, r.f.roleIDByName(t, r.tok, roleName))
	return m, r.f.loginToken(t, m.email, m.password)
}

func (r purchaseRig) as(t *testing.T, tok, method, path string, body any) httpResp {
	t.Helper()
	return r.f.authedJSON(t, method, purchaseBase+path, tok, body)
}

func wantStatus(t *testing.T, what string, got httpResp, status int, code string) {
	t.Helper()
	if got.status != status {
		t.Fatalf("%s: %d %s, want %d %s", what, got.status, got.body, status, code)
	}
	if code != "" {
		if c, _ := invObj(t, got.body)["error"].(string); c != code {
			t.Fatalf("%s: code %q, want %q (%s)", what, c, code, got.body)
		}
	}
}

// heldBill books goods in against an order and enters a bill 8% above the order's rate (held), entered by
// the given token; it returns the receipt and the bill.
func (r purchaseRig) heldBill(t *testing.T, enteredBy string) (grn, bill string) {
	t.Helper()
	po := r.placedOrder(t)
	rc := r.receipt(po, 50, 0, 0)
	rc.SupplierRef = "CH-HELD"
	st, out := r.post(t, "/goods-receipts", rc)
	if st != http.StatusCreated {
		t.Fatalf("receipt: %d %v", st, out)
	}
	grn, _ = out["id"].(string)
	r.waitStatus(t, "/goods-receipts/"+grn, "received") // a pending receipt is not billable
	rate := int64(5400)
	// 10 x 54.00 = 540.00, IGST 5% = 27.00 (supplier 27, company 29)
	total := int64(54000 + 2700)
	b := r.as(t, enteredBy, http.MethodPost, "/bills", purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "HELD-1",
		BillDate: time.Now().UTC().Format(time.DateOnly), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 10, RatePaise: &rate}}})
	wantStatus(t, "held bill", b, http.StatusCreated, "")
	bill, _ = invObj(t, b.body)["id"].(string)
	return grn, bill
}

func TestE2E_Purchase_PersonaGates(t *testing.T) {
	r := newPurchaseRig(t)
	_, godown := r.persona(t, "godown", role.SystemRoles.Tenant.DispatchExecutive)
	_, accountsExec := r.persona(t, "acctexec", role.SystemRoles.Tenant.AccountsExecutive)
	_, accountsMgr := r.persona(t, "acctmgr", role.SystemRoles.Tenant.AccountsManager)
	_, purchaseMgr := r.persona(t, "purchmgr", role.SystemRoles.Tenant.PurchaseManager)
	_, purchaseExec := r.persona(t, "purchexec", role.SystemRoles.Tenant.PurchaseExecutive)

	// PUR-I13: the godown picks the supplier of a receipt and books goods in against an order...
	wantStatus(t, "godown supplier options", r.as(t, godown, http.MethodGet, "/suppliers/options", nil), http.StatusOK, "")
	po := r.placedOrder(t)
	rc := r.receipt(po, 10, 0, 0)
	rc.SupplierRef = "CH-GODOWN"
	wantStatus(t, "godown books goods in", r.as(t, godown, http.MethodPost, "/goods-receipts", rc), http.StatusCreated, "")
	// ...but not without an order (purchase.receipts.direct), and reads no money (PUR-I5)
	direct := r.receipt("", 5, 0, 0)
	direct.SupplierRef = "CH-DIRECT"
	direct.Lines[0].POLineNo = 0
	wantStatus(t, "godown direct receipt", r.as(t, godown, http.MethodPost, "/goods-receipts", direct), http.StatusForbidden, "direct_receipt_not_allowed")
	wantStatus(t, "godown payables", r.as(t, godown, http.MethodGet, "/payables", nil), http.StatusForbidden, "")
	sup := invObj(t, r.as(t, godown, http.MethodGet, "/suppliers/"+r.supplierID, nil).body)
	if _, has := sup["outstanding_paise"]; has {
		t.Fatalf("the godown reads the supplier's balance: %v", sup)
	}
	wantStatus(t, "godown statement", r.as(t, godown, http.MethodGet, "/suppliers/"+r.supplierID+"/ledger-entries", nil), http.StatusForbidden, "")
	sum := invObj(t, r.as(t, godown, http.MethodGet, "/summary", nil).body)
	if _, has := sum["ageing"]; has {
		t.Fatalf("the godown reads the payables ageing: %v", sum)
	}
	if _, has := sum["orders_awaiting"]; !has {
		t.Fatalf("the godown lost the orders it may read: %v", sum)
	}
	// the purchase executive reads suppliers but no balance either
	if _, has := invObj(t, r.as(t, purchaseExec, http.MethodGet, "/suppliers/"+r.supplierID, nil).body)["on_account_paise"]; has {
		t.Fatal("the purchase executive reads the supplier's advances")
	}

	// PUR-I13: accounts picks the batch of a return
	wantStatus(t, "accounts reads stock", r.f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products", accountsExec, nil), http.StatusOK, "")

	// PUR-I4: maker-checker. Accounts enters a held bill; neither its maker nor the executive may release it
	_, bill := r.heldBill(t, accountsMgr)
	wantStatus(t, "executive releases", r.as(t, accountsExec, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil), http.StatusForbidden, "")
	wantStatus(t, "maker releases", r.as(t, accountsMgr, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil), http.StatusForbidden, "own_bill")
	if got := r.get(t, "/bills/"+bill)["review"]; got != "needs_review" {
		t.Fatalf("a refused release changed the bill: %v", got)
	}
	ok := r.as(t, purchaseMgr, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil)
	wantStatus(t, "checker releases", ok, http.StatusOK, "")
	if b := invObj(t, ok.body); b["review"] != "ok" || b["variance_accepted_by_membership_id"] == "" {
		t.Fatalf("released bill: %v", b)
	}
}

// ADR 0074: a member who may release a held bill but not read bills gets 204, and the release commits.
func TestE2E_Purchase_WriterWithoutReadAnswers204(t *testing.T) {
	r := newPurchaseRig(t)
	_, bill := r.heldBill(t, r.tok)
	pu := permission.IdentityPermissions.Purchase
	_, tok := r.f.writerWith(t, r.reg, "checker204", []string{pu.Bills.AcceptVariance}, nil)
	r.f.want204(t, "release without bills.read", r.as(t, tok, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil))
	if got := r.get(t, "/bills/"+bill)["review"]; got != "ok" {
		t.Fatalf("the 204 release did not commit: %v", got)
	}
}

// Another company's bill, goods receipt and challan are 404, to read and to write.
func TestE2E_Purchase_CrossTenantIsNotFound(t *testing.T) {
	a := newPurchaseRig(t)
	grn, bill := a.heldBill(t, a.tok)
	st, out := a.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton X"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: intPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("material: %d %v", st, out)
	}
	mat, _ := out["id"].(string)
	if st, out = a.post(t, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 100, Reason: "opening"}); st != http.StatusOK {
		t.Fatalf("stock: %d %v", st, out)
	}
	st, out = a.post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: a.supplierID, ChallanDate: time.Now().UTC().Format(time.DateOnly),
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: mat, QtySent: 10, ValuePaise: 1000}}})
	if st != http.StatusCreated {
		t.Fatalf("challan: %d %v", st, out)
	}
	challan, _ := out["id"].(string)

	// another company on the same server; its owner holds every purchase permission (tenant.admin)
	other := a.f.registerAndLogin(t, "purchase-other")
	b := purchaseRig{f: a.f, tok: other.AccessToken, reg: other}
	for _, path := range []string{"/bills/" + bill, "/goods-receipts/" + grn, "/job-work-challans/" + challan} {
		wantStatus(t, "read "+path, b.as(t, b.tok, http.MethodGet, path, nil), http.StatusNotFound, "")
	}
	wantStatus(t, "release another company's bill", b.as(t, b.tok, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil), http.StatusNotFound, "bill_not_found")
	wantStatus(t, "receive on another company's challan", b.as(t, b.tok, http.MethodPost, "/job-work-challans/"+challan+"/receipts",
		purchaseports.ChallanReceiptRequest{ReceivedOn: time.Now().UTC().Format(time.DateOnly), ChallanRef: "X",
			Lines: []purchaseports.ChallanReceiptLineDto{{LineNo: 1, QtyReturned: 1}}}), http.StatusNotFound, "job_work_not_found")
	if got := a.get(t, "/bills/"+bill)["review"]; got != "needs_review" {
		t.Fatalf("another company changed the bill: %v", got)
	}
}
