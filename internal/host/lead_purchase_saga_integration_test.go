//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP bounds the container start; each request uses t.Context().
// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
// Postgres; the saga's hops are asynchronous by design and the tests wait on the resource they read.
package host_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

func TestHTTP_Marketplace_BuyFreeEndToEnd(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Saga Pharmacy")
	b := f.BuyerWithAllowance(t, "sagabuyer", 3)

	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	dto := f.WaitPurchase(t, b, id, "confirmed")
	if dto.AmountPaisa == nil || *dto.AmountPaisa != 0 || dto.PricingMode == nil || *dto.PricingMode != "complimentary" || dto.Stalled {
		t.Errorf("purchase = %+v, want confirmed at 0 paisa in complimentary mode", dto)
	}
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.Body, &wallet); err != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1 (%v)", w.Body, wallet.AllowanceUsed, err)
	}
	// The CRM hop: the purchased lead lands in the buyer's CRM with its name and phone.
	crmLeads := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	hosttest.WaitFor(t, "the purchased lead in the buyer's CRM", func() bool {
		l, err := crmLeads.GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id)
		return err == nil && l.Profile().ContactName == "Saga Pharmacy" && l.Profile().PhoneE164 != ""
	})
	if r := f.RequestPurchase(t, b, lead); r.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, r.Body) != platformports.ErrCodeAlreadyOwned {
		t.Errorf("buying it again: %d %s, want 409 already_owned", r.Status, r.Body)
	}
}

// An operator scoped into a company by X-Tenant-Id reads that company's purchase, as it reads its wallet: the read uses
// the effective tenant, not the operator's own.
func TestHTTP_Marketplace_AnOperatorScopedByHeaderReadsThePurchase(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Scoped Pharmacy")
	b := f.BuyerWithAllowance(t, "scopedbuyer", 3)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")

	reader := hosttest.MintOperatorJWTExact(t, f.Id, "", []string{permission.IdentityPermissions.Marketplace.Purchases.Read, permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.Id.DoWithHeaders(t, http.MethodGet, "/api/v1/marketplace/purchases/"+id, reader, nil, map[string]string{"X-Tenant-Id": b.TenantID})
	var dto platformports.PurchaseDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.ID != id {
		t.Fatalf("scoped read: %d %s, want the company's purchase", r.Status, r.Body)
	}
}
