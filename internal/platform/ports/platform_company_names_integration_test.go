//go:build integration

// arch-test:no-timeout-needed — per-request HTTP uses t.Context(); the fixture bounds its own startup.
// arch-test:no-synctest — the trail row is written by the scope middleware over real HTTP.

// RW3-1: a platform row that names a company by id also names it: the person's memberships carry
// tenant_display_name and tenant_slug, the access trail carries tenant_display_name.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_PlatformReads_NameTheCompanyBesideItsId(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.RegisterAndLogin(t, "rwnamed")
	const operatorID = "0190a000-0000-7000-8000-0000000000f1"
	operator := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{p.TenantsView, p.TenantsManage, p.UsersView, p.AuditView}, false)

	// the person's memberships: the company's name and slug beside tenant_id
	var mems ports.ListPersonMembershipsResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/persons/"+company.PersonID+"/memberships", operator, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &mems) != nil || len(mems.Memberships) != 1 {
		t.Fatalf("memberships: %d %s", r.Status, r.Body)
	}
	if m := mems.Memberships[0]; m.TenantID != company.TenantID || m.TenantDisplayName != "rwnamed" || m.TenantSlug != company.Slug {
		t.Errorf("membership = tenant %q name %q slug %q, want %q %q %q", m.TenantID, m.TenantDisplayName, m.TenantSlug, company.TenantID, "rwnamed", company.Slug)
	}

	// the access trail: the company's name beside tenant_id
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/tenants/"+company.TenantID+"/audit/events", operator, nil,
		map[string]string{"X-Tenant-Scope-Reason": "support ticket 7102"}); r.Status != http.StatusOK {
		t.Fatalf("operator reads the feed: %d %s", r.Status, r.Body)
	}
	var trail ports.ListPlatformAccessResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, operator, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &trail) != nil || len(trail.Entries) != 1 {
		t.Fatalf("trail: %d %s", r.Status, r.Body)
	}
	if e := trail.Entries[0]; e.TenantID != company.TenantID || e.TenantDisplayName != "rwnamed" {
		t.Errorf("trail row = tenant %q name %q, want %q %q", e.TenantID, e.TenantDisplayName, company.TenantID, "rwnamed")
	}
}
