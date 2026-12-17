//go:build integration

// arch-test:no-timeout-needed — newPlatformE2E → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Marketplace end-to-end tests (design 2026-12-17 w2-marketplace): the company routes under
// /api/v1/marketplace/* and /api/v1/lead-wallet, over the real mux and Postgres.

package main

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// TestE2E_Marketplace_BrowseAsTenant: a holder of marketplace.leads.browse reads the browse on the
// tenant plane, and the retired platform path is gone.
func TestE2E_Marketplace_BrowseAsTenant(t *testing.T) {
	f := newPlatformE2E(t)
	buyer := f.id.registerAndLogin(t, "mkbrowse")
	buyer.AccessToken = f.mintBuyerToken(t, buyer)

	if r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", buyer.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("browse: %d %s", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", buyer.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("wallet: %d %s", r.status, r.body)
	}
	for _, old := range []string{"/api/v1/platform/marketplace/leads", "/api/v1/platform/lead-credits/balance"} {
		if r := f.id.authedJSON(t, http.MethodGet, old, buyer.AccessToken, nil); r.status != http.StatusNotFound && r.status != http.StatusForbidden {
			t.Errorf("retired %s answers %d %s; want it gone", old, r.status, r.body)
		}
	}
}

// TestE2E_Marketplace_PurchaseRefusesOperatorScope: a purchase spends the buyer's own allowance, so an
// operator's X-Tenant-Id is refused.
func TestE2E_Marketplace_PurchaseRefusesOperatorScope(t *testing.T) {
	f := newPlatformE2E(t)
	b := f.id.registerAndLogin(t, "mkscope")
	op := f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", op,
		platformports.PurchaseLeadRequest{LeadID: unknownTenantID}, scopeHdr(b.TenantID))
	if r.status != http.StatusForbidden || decodeErrorCode(t, r.body) != "tenant_scope_not_supported" {
		t.Fatalf("purchase under scope: %d %s", r.status, r.body)
	}
}

// TestE2E_Marketplace_PurchaseRefusedWhileImpersonating: an impersonation session never buys.
func TestE2E_Marketplace_PurchaseRefusedWhileImpersonating(t *testing.T) {
	f := newE2EFixture(t)
	target := f.registerAndLogin(t, "mkimp")
	_, sess := f.openImpersonation(t, target.TenantID)
	f.requireImpersonationRefused(t, "marketplace purchase", http.MethodPost, "/api/v1/marketplace/purchases", sess.AccessToken,
		platformports.PurchaseLeadRequest{LeadID: unknownTenantID})
}

// TestE2E_Marketplace_BrowseUnderOperatorScopeIsARead: an operator's X-Tenant-Id reads the scoped
// company's browse (a read on the tenant plane).
func TestE2E_Marketplace_BrowseUnderOperatorScopeIsARead(t *testing.T) {
	f := newPlatformE2E(t)
	b := f.id.registerAndLogin(t, "mkread")
	op := f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.id.doWithHeaders(t, http.MethodGet, "/api/v1/marketplace/leads", op, nil, scopeHdr(b.TenantID))
	if r.status != http.StatusOK {
		t.Fatalf("browse under scope: %d %s", r.status, r.body)
	}
}
