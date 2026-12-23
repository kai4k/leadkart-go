//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// The tenant lookup (GET /tenants?slug=) reads a tenant's full profile (GST,
// PAN, drug licence, admin phone and address, password policy), so they need
// identity.tenants.view (tenant.admin implies it in its own tenant) or
// platform.tenants.view. Authentication alone is not enough. Inside the gate the
// answers stay enumeration-safe: an ordinary tenant sees only its own tenant.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_TenantLookup_CrossTenantNeedsOperatorAuthority(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "lookupb")
	p := permission.IdentityPermissions
	zero := hosttest.MintOperatorJWTExact(t, f, "", nil, false)
	viewer := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)
	super := f.MintPlatformTokenWith(t, nil, true)

	if r, _ := f.TenantsBySlug(t, zero, b.Slug); r.Status != http.StatusForbidden {
		t.Errorf("zero-permission platform member ?slug=: %d, want 403", r.Status)
	}
	for name, tok := range map[string]string{"platform.tenants.view": viewer, "super user": super} {
		if r, got := f.TenantsBySlug(t, tok, b.Slug); r.Status != http.StatusOK || len(got) != 1 {
			t.Errorf("%s ?slug=: %d with %d tenants, want 200 with 1", name, r.Status, len(got))
		}
	}
	// An ordinary tenant admin still reads its own tenant.
	if r, got := f.TenantsBySlug(t, b.AccessToken, b.Slug); r.Status != http.StatusOK || len(got) != 1 {
		t.Errorf("tenant admin own slug: %d with %d tenants, want 200 with 1", r.Status, len(got))
	}
}

// A member of an ordinary tenant with no permissions used to read the whole
// TenantDto of their own tenant through the slug lookup (authentication-only);
// tenants/{id} already refused them. Now both agree.
func TestHTTP_TenantLookup_ZeroPermissionMemberRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "lookupown")
	_, memberTok := f.CreateMemberAndLogin(t, owner, "lookupmember")

	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID, memberTok, nil); r.Status != http.StatusForbidden {
		t.Fatalf("control, GET /tenants/{id}: %d %s, want 403", r.Status, r.Body)
	}
	if r, _ := f.TenantsBySlug(t, memberTok, owner.Slug); r.Status != http.StatusForbidden {
		t.Errorf("zero-permission member ?slug= (own tenant): %d, want 403", r.Status)
	}
}

// A tenant admin sees its own tenant and nothing else, with the enumeration-safe
// answer (an empty list) for any other slug.
func TestHTTP_TenantLookup_TenantAdminSeesOnlyOwnTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "lookupa")
	b := f.RegisterAndLogin(t, "lookupb2")

	if r, got := f.TenantsBySlug(t, a.AccessToken, a.Slug); r.Status != http.StatusOK || len(got) != 1 {
		t.Errorf("admin ?slug= own: %d with %d, want 200 with 1", r.Status, len(got))
	}
	if r, got := f.TenantsBySlug(t, a.AccessToken, b.Slug); r.Status != http.StatusOK || len(got) != 0 {
		t.Errorf("admin ?slug= other tenant: %d with %d, want 200 with 0", r.Status, len(got))
	}
}
