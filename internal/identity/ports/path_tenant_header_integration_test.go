//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// Path-tenant routes decide by their own gate: an X-Tenant-Id equal to the URL
// tenant changes nothing (the BFF always sends it while a tenant is selected),
// a different one is a 400 conflict, and no answer depends on whether the
// tenant exists or is suspended.

package ports_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// An operator holding only the route's permission (no platform.tenants.view)
// gets the same answer with the matching header as without it.
func TestHTTP_PathTenantRoutes_MatchingHeaderEqualsNoHeader(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	v := f.RegisterAndLogin(t, "pathhdr")

	manage := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsManage}, false)
	profile := ports.UpdateTenantProfileRequest{LegalName: "Header Path Pvt Ltd", DisplayName: "Header Path"}
	for name, hdr := range map[string]map[string]string{"without header": nil, "with matching header": hosttest.ScopeHdr(v.TenantID)} {
		if r := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/tenants/"+v.TenantID+"/profile", manage, profile, hdr); r.Status != http.StatusOK {
			t.Errorf("platform.tenants.manage PATCH profile %s: %d %s, want 200", name, r.Status, r.Body)
		}
	}

	susp := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Tenants.Suspend, p.Tenants.Activate}, false)
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants/"+v.TenantID+"/suspend", susp, ports.SuspendTenantRequest{Reason: "path header test"}, hosttest.ScopeHdr(v.TenantID)); r.Status != http.StatusNoContent { // suspend without tenants.view: committed, no body (ADR 0074)
		t.Errorf("identity.tenants.suspend POST suspend with matching header: %d %s, want 204", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants/"+v.TenantID+"/activate", susp, nil, hosttest.ScopeHdr(v.TenantID)); r.Status != http.StatusNoContent {
		t.Errorf("identity.tenants.activate POST activate with matching header: %d %s, want 204", r.Status, r.Body)
	}
}

// A header naming a different tenant than the URL stays a 400 conflict.
func TestHTTP_PathTenantRoutes_ConflictingHeaderIs400(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	a := f.RegisterAndLogin(t, "pathcfa")
	b := f.RegisterAndLogin(t, "pathcfb")
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsManage, p.Tenants.Suspend}, false)
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPatch, "/api/v1/tenants/" + a.TenantID + "/profile", ports.UpdateTenantProfileRequest{LegalName: "X Pvt Ltd", DisplayName: "X"}},
		{http.MethodPost, "/api/v1/tenants/" + a.TenantID + "/suspend", ports.SuspendTenantRequest{Reason: "conflict test"}},
	} {
		r := f.DoWithHeaders(t, rt.method, rt.path, op, rt.body, hosttest.ScopeHdr(b.TenantID))
		if r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_conflict" {
			t.Errorf("%s %s with another tenant's header: %d %s, want 400 tenant_scope_conflict", rt.method, rt.path, r.Status, r.Body)
		}
	}
}

// No enumeration oracle: a zero-permission platform member gets the route
// gate's 403 for an existing, an unknown and a suspended tenant alike, with the
// matching header and without it.
func TestHTTP_PathTenantRoutes_ZeroPermissionAnswerIsUniform(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	zero := hosttest.MintOperatorJWTExact(t, f, "", nil, false)
	existing := f.RegisterAndLogin(t, "pathuni1")
	suspended := f.RegisterAndLogin(t, "pathuni2")
	su := f.MintPlatformTokenWith(t, nil, true)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+suspended.TenantID+"/suspend", su, ports.SuspendTenantRequest{Reason: "uniformity test"}); r.Status >= 300 {
		t.Fatalf("suspend fixture tenant: %d %s", r.Status, r.Body)
	}
	routes := []struct {
		method, suffix string
		body           any
	}{
		{http.MethodPatch, "/api/v1/tenants/%s/profile", ports.UpdateTenantProfileRequest{LegalName: "Y Pvt Ltd", DisplayName: "Y"}},
		{http.MethodPost, "/api/v1/tenants/%s/suspend", ports.SuspendTenantRequest{Reason: "uniformity test"}},
	}
	for _, rt := range routes {
		var want string
		for name, id := range map[string]string{"existing": existing.TenantID, "unknown": hosttest.UnknownTenantID, "suspended": suspended.TenantID} {
			for hname, hdr := range map[string]map[string]string{"no header": nil, "matching header": hosttest.ScopeHdr(id)} {
				path := fmt.Sprintf(rt.suffix, id)
				r := f.DoWithHeaders(t, rt.method, path, zero, rt.body, hdr)
				if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "forbidden" {
					t.Errorf("%s %s (%s, %s): %d %s, want the route gate's 403 forbidden", rt.method, path, name, hname, r.Status, r.Body)
					continue
				}
				if want == "" {
					want = string(r.Body)
				} else if string(r.Body) != want {
					t.Errorf("%s (%s, %s): body differs (enumeration oracle): %s vs %s", rt.method+" "+rt.suffix, name, hname, r.Body, want)
				}
			}
		}
	}
}
