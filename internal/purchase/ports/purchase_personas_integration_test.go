//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes against a real Postgres; virtual time cannot
// model that.

// The Purchase permission and isolation rules end to end (PUR-I11): each seeded persona is gated the way
// its role says (the godown books goods in against an order but not without one and reads no money,
// accounts cannot release a bill it may enter, the maker of a bill never releases it), a writer who may
// not read answers 204 (ADR 0074), and another company's bill, receipt and challan are 404 to read and
// to write.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

func TestHTTP_Purchase_PersonaGates(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, godown := r.Persona(t, "godown", role.SystemRoles.Tenant.DispatchExecutive)
	_, accountsExec := r.Persona(t, "acctexec", role.SystemRoles.Tenant.AccountsExecutive)
	_, accountsMgr := r.Persona(t, "acctmgr", role.SystemRoles.Tenant.AccountsManager)
	_, purchaseMgr := r.Persona(t, "purchmgr", role.SystemRoles.Tenant.PurchaseManager)
	_, purchaseExec := r.Persona(t, "purchexec", role.SystemRoles.Tenant.PurchaseExecutive)

	// PUR-I13: the godown picks the supplier of a receipt and books goods in against an order...
	hosttest.WantStatus(t, "godown supplier options", r.As(t, godown, http.MethodGet, "/suppliers/options", nil), http.StatusOK, "")
	po := r.PlacedOrder(t)
	rc := r.Receipt(po, 10, 0, 0)
	rc.SupplierRef = "CH-GODOWN"
	hosttest.WantStatus(t, "godown books goods in", r.As(t, godown, http.MethodPost, "/goods-receipts", rc), http.StatusCreated, "")
	// ...but not without an order (purchase.receipts.direct), and reads no money (PUR-I5)
	direct := r.Receipt("", 5, 0, 0)
	direct.SupplierRef = "CH-DIRECT"
	direct.Lines[0].POLineNo = 0
	hosttest.WantStatus(t, "godown direct receipt", r.As(t, godown, http.MethodPost, "/goods-receipts", direct), http.StatusForbidden, "direct_receipt_not_allowed")
	hosttest.WantStatus(t, "godown payables", r.As(t, godown, http.MethodGet, "/payables", nil), http.StatusForbidden, "")
	sup := hosttest.InvObj(t, r.As(t, godown, http.MethodGet, "/suppliers/"+r.SupplierID, nil).Body)
	if _, has := sup["outstanding_paise"]; has {
		t.Fatalf("the godown reads the supplier's balance: %v", sup)
	}
	hosttest.WantStatus(t, "godown statement", r.As(t, godown, http.MethodGet, "/suppliers/"+r.SupplierID+"/ledger-entries", nil), http.StatusForbidden, "")
	sum := hosttest.InvObj(t, r.As(t, godown, http.MethodGet, "/summary", nil).Body)
	if _, has := sum["ageing"]; has {
		t.Fatalf("the godown reads the payables ageing: %v", sum)
	}
	if _, has := sum["orders_awaiting"]; !has {
		t.Fatalf("the godown lost the orders it may read: %v", sum)
	}
	// the purchase executive reads suppliers but no balance either
	if _, has := hosttest.InvObj(t, r.As(t, purchaseExec, http.MethodGet, "/suppliers/"+r.SupplierID, nil).Body)["on_account_paise"]; has {
		t.Fatal("the purchase executive reads the supplier's advances")
	}

	// PUR-I13: accounts picks the batch of a return
	hosttest.WantStatus(t, "accounts reads stock", r.F.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products", accountsExec, nil), http.StatusOK, "")

	// PUR-I4: maker-checker. Accounts enters a held bill; neither its maker nor the executive may release it
	_, bill := r.HeldBill(t, accountsMgr)
	hosttest.WantStatus(t, "executive releases", r.As(t, accountsExec, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil), http.StatusForbidden, "")
	hosttest.WantStatus(t, "maker releases", r.As(t, accountsMgr, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil), http.StatusForbidden, "own_bill")
	if got := r.Get(t, "/bills/"+bill)["review"]; got != "needs_review" {
		t.Fatalf("a refused release changed the bill: %v", got)
	}
	ok := r.As(t, purchaseMgr, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil)
	hosttest.WantStatus(t, "checker releases", ok, http.StatusOK, "")
	if b := hosttest.InvObj(t, ok.Body); b["review"] != "ok" || b["variance_accepted_by_membership_id"] == "" {
		t.Fatalf("released bill: %v", b)
	}
}

// ADR 0074: a member who may release a held bill but not read bills gets 204, and the release commits.
func TestHTTP_Purchase_WriterWithoutReadAnswers204(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, bill := r.HeldBill(t, r.Tok)
	pu := permission.IdentityPermissions.Purchase
	_, tok := r.F.WriterWith(t, r.Reg, "checker204", []string{pu.Bills.AcceptVariance}, nil)
	r.F.Want204(t, "release without bills.read", r.As(t, tok, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil))
	if got := r.Get(t, "/bills/"+bill)["review"]; got != "ok" {
		t.Fatalf("the 204 release did not commit: %v", got)
	}
}

// Another company's bill, goods receipt and challan are 404, to read and to write.
func TestHTTP_Purchase_CrossTenantIsNotFound(t *testing.T) {
	t.Parallel()
	a := hosttest.NewPurchaseRig(t)
	grn, bill := a.HeldBill(t, a.Tok)
	st, out := a.Post(t, "/materials", purchaseports.MaterialRequest{Name: hosttest.Ptr("Carton X"), Unit: hosttest.Ptr("nos"), HSN: hosttest.Ptr("4819"), GSTRateBps: hosttest.IntPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("material: %d %v", st, out)
	}
	mat, _ := out["id"].(string)
	if st, out = a.Post(t, "/materials/"+mat+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 100, Reason: "opening"}); st != http.StatusOK {
		t.Fatalf("stock: %d %v", st, out)
	}
	st, out = a.Post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: a.SupplierID, ChallanDate: hosttest.PurchaseToday(),
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: mat, QtySent: 10, ValuePaise: 1000}}})
	if st != http.StatusCreated {
		t.Fatalf("challan: %d %v", st, out)
	}
	challan, _ := out["id"].(string)

	// another company on the same server; its owner holds every purchase permission (tenant.admin)
	other := a.F.RegisterAndLogin(t, "purchase-other")
	b := hosttest.PurchaseRig{F: a.F, Tok: other.AccessToken, Reg: other}
	for _, path := range []string{"/bills/" + bill, "/goods-receipts/" + grn, "/job-work-challans/" + challan} {
		hosttest.WantStatus(t, "read "+path, b.As(t, b.Tok, http.MethodGet, path, nil), http.StatusNotFound, "")
	}
	hosttest.WantStatus(t, "release another company's bill", b.As(t, b.Tok, http.MethodPost, "/bills/"+bill+"/variance-acceptances", nil), http.StatusNotFound, "bill_not_found")
	hosttest.WantStatus(t, "receive on another company's challan", b.As(t, b.Tok, http.MethodPost, "/job-work-challans/"+challan+"/receipts",
		purchaseports.ChallanReceiptRequest{ReceivedOn: hosttest.PurchaseToday(), ChallanRef: "X",
			Lines: []purchaseports.ChallanReceiptLineDto{{LineNo: 1, QtyReturned: 1}}}), http.StatusNotFound, "job_work_not_found")
	if got := a.Get(t, "/bills/"+bill)["review"]; got != "needs_review" {
		t.Fatalf("another company changed the bill: %v", got)
	}
}
