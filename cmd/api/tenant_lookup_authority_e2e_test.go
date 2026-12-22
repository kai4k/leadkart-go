//go:build integration

// arch-test:no-timeout-needed — newE2EFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// The tenant lookup (GET /tenants?slug=) reads a tenant's full profile (GST,
// PAN, drug licence, admin phone and address, password policy), so they need
// identity.tenants.view (tenant.admin implies it in its own tenant) or
// platform.tenants.view. Authentication alone is not enough. Inside the gate the
// answers stay enumeration-safe: an ordinary tenant sees only its own tenant.

package main

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

func TestE2E_TenantLookup_CrossTenantNeedsOperatorAuthority(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	b := f.registerAndLogin(t, "lookupb")
	p := permission.IdentityPermissions
	zero := mintOperatorJWTExact(t, f, "", nil, false)
	viewer := mintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)
	super := f.mintPlatformTokenWith(t, nil, true)

	if r, _ := f.tenantsBySlug(t, zero, b.Slug); r.status != http.StatusForbidden {
		t.Errorf("zero-permission platform member ?slug=: %d, want 403", r.status)
	}
	for name, tok := range map[string]string{"platform.tenants.view": viewer, "super user": super} {
		if r, got := f.tenantsBySlug(t, tok, b.Slug); r.status != http.StatusOK || len(got) != 1 {
			t.Errorf("%s ?slug=: %d with %d tenants, want 200 with 1", name, r.status, len(got))
		}
	}
	// An ordinary tenant admin still reads its own tenant.
	if r, got := f.tenantsBySlug(t, b.AccessToken, b.Slug); r.status != http.StatusOK || len(got) != 1 {
		t.Errorf("tenant admin own slug: %d with %d tenants, want 200 with 1", r.status, len(got))
	}
}

// A member of an ordinary tenant with no permissions used to read the whole
// TenantDto of their own tenant through the slug lookup (authentication-only);
// tenants/{id} already refused them. Now both agree.
func TestE2E_TenantLookup_ZeroPermissionMemberRefused(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "lookupown")
	_, memberTok := f.createMemberAndLogin(t, owner, "lookupmember")

	if r := f.authedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID, memberTok, nil); r.status != http.StatusForbidden {
		t.Fatalf("control, GET /tenants/{id}: %d %s, want 403", r.status, r.body)
	}
	if r, _ := f.tenantsBySlug(t, memberTok, owner.Slug); r.status != http.StatusForbidden {
		t.Errorf("zero-permission member ?slug= (own tenant): %d, want 403", r.status)
	}
}

// A tenant admin sees its own tenant and nothing else, with the enumeration-safe
// answer (an empty list) for any other slug.
func TestE2E_TenantLookup_TenantAdminSeesOnlyOwnTenant(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "lookupa")
	b := f.registerAndLogin(t, "lookupb2")

	if r, got := f.tenantsBySlug(t, a.AccessToken, a.Slug); r.status != http.StatusOK || len(got) != 1 {
		t.Errorf("admin ?slug= own: %d with %d, want 200 with 1", r.status, len(got))
	}
	if r, got := f.tenantsBySlug(t, a.AccessToken, b.Slug); r.status != http.StatusOK || len(got) != 0 {
		t.Errorf("admin ?slug= other tenant: %d with %d, want 200 with 0", r.status, len(got))
	}
}
