//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f E2eFixture) TenantStatusOf(t *testing.T, tenantID string) string {
	t.Helper()
	return f.TenantOf(t, tenantID).Status
}

func (f E2eFixture) TenantOf(t *testing.T, tenantID string) db.IdentityTenant {
	t.Helper()
	return identitytest.TenantByID(t.Context(), t, f.Pool, tenantID)
}

func (f E2eFixture) ActiveFamiliesOfTenant(t *testing.T, tenantID string) int {
	t.Helper()
	return len(identitytest.ActiveFamilies(t.Context(), t, f.Pool, tenancy.ID(tenantID)))
}

func (f E2eFixture) SuspendTenantHTTP(t *testing.T, tenantID string) {
	t.Helper()
	su := f.MintPlatformTokenWith(t, nil, true)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+tenantID+"/suspend", su, ports.SuspendTenantRequest{Reason: "payment overdue 2026-11"}); r.Status != http.StatusOK {
		t.Fatalf("suspend: %d %s", r.Status, r.Body)
	}
}

func (f E2eFixture) ActivateTenantHTTP(t *testing.T, tenantID string) {
	t.Helper()
	su := f.MintPlatformTokenWith(t, nil, true)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+tenantID+"/activate", su, nil); r.Status != http.StatusOK {
		t.Fatalf("activate: %d %s", r.Status, r.Body)
	}
}
