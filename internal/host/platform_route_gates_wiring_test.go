//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// Platform routes are gated on their PERMISSION, not on platform-tenant
// membership alone (ADR 0068). A platform-tenant member holding no permission
// must be refused on every mutating and cross-tenant platform route, with or
// without X-Tenant-Id, and the victim must be untouched.
// Wiring layer: the permission gate every platform route passes through, route by route.

package host_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

type platformRoute struct {
	name   string
	method string
	path   func(v hosttest.RegisteredTenant) string
	body   func(v hosttest.RegisteredTenant) any
}

func platformGateRoutes() []platformRoute {
	reason := func(hosttest.RegisteredTenant) any { return ports.SuspendTenantRequest{Reason: "gate test reason"} }
	none := func(hosttest.RegisteredTenant) any { return nil }
	return []platformRoute{
		{"suspend tenant", http.MethodPost, func(v hosttest.RegisteredTenant) string { return "/api/v1/tenants/" + v.TenantID + "/suspend" }, reason},
		{"activate tenant", http.MethodPost, func(v hosttest.RegisteredTenant) string { return "/api/v1/tenants/" + v.TenantID + "/activate" }, none},
		{"global suspend person", http.MethodPost, func(v hosttest.RegisteredTenant) string {
			return "/api/v1/platform/persons/" + v.PersonID + "/global-suspend"
		},
			func(hosttest.RegisteredTenant) any {
				return ports.GlobalSuspendPersonRequest{Reason: "gate test reason"}
			}},
		{"lift global suspension", http.MethodPost, func(v hosttest.RegisteredTenant) string {
			return "/api/v1/platform/persons/" + v.PersonID + "/lift-global-suspension"
		}, none},
		{"update person profile", http.MethodPatch, func(v hosttest.RegisteredTenant) string { return "/api/v1/platform/persons/" + v.PersonID + "/profile" },
			func(hosttest.RegisteredTenant) any {
				return ports.UpdatePersonProfileRequest{FirstName: "Hijacked", LastName: "Name"}
			}},
		{"create impersonation session", http.MethodPost, func(hosttest.RegisteredTenant) string { return "/api/v1/platform/impersonation/sessions" },
			func(v hosttest.RegisteredTenant) any {
				return ports.CreateImpersonationSessionRequest{TargetTenantID: v.TenantID, Reason: "ticket #1 gate test", DurationMinutes: 30}
			}},
		{"list impersonation sessions", http.MethodGet, func(hosttest.RegisteredTenant) string { return "/api/v1/platform/impersonation/sessions" }, none},
		{"list all tenants", http.MethodGet, func(hosttest.RegisteredTenant) string { return "/api/v1/platform/tenants" }, none},
		{"get person", http.MethodGet, func(v hosttest.RegisteredTenant) string { return "/api/v1/platform/persons/" + v.PersonID }, none},
		{"get person by email", http.MethodGet, func(v hosttest.RegisteredTenant) string {
			return "/api/v1/platform/persons?email=" + url.QueryEscape(v.Email)
		}, none},
		{"list person memberships", http.MethodGet, func(v hosttest.RegisteredTenant) string {
			return "/api/v1/platform/persons/" + v.PersonID + "/memberships"
		}, none},
		{"platform stats", http.MethodGet, func(hosttest.RegisteredTenant) string { return "/api/v1/platform/stats" }, none},
		{"omni search", http.MethodGet, func(hosttest.RegisteredTenant) string { return "/api/v1/search?q=gate" }, none},
	}
}

// owner ruling 2026-11-21: registration creates active companies

// A platform-tenant member with ZERO permissions is refused on every mutating
// and cross-tenant platform route, with and without X-Tenant-Id; nothing changes.
func TestWiring_PlatformGates_ZeroPermissionMemberRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	zero := hosttest.MintOperatorJWTExact(t, f, "", nil, false)
	for _, rt := range platformGateRoutes() {
		for _, withHeader := range []bool{false, true} {
			v := f.RegisterAndLogin(t, "gatevictim")
			var hdr map[string]string
			label := rt.name + " no header"
			if withHeader {
				hdr = hosttest.ScopeHdr(v.TenantID)
				label = rt.name + " with X-Tenant-Id"
			}
			before := f.GetUser(t, v.AccessToken, v.MembershipID)
			r := f.DoWithHeaders(t, rt.method, rt.path(v), zero, rt.body(v), hdr)
			if r.Status != http.StatusForbidden {
				t.Errorf("%s: zero-permission platform member got %d %s, want 403", label, r.Status, r.Body)
			}
			f.AssertVictimIntact(t, label, v)
			f.AssertPersonNamesUnchanged(t, label, v, before)
		}
	}
	// None of the attempts above may have opened an impersonation session.
	lister := hosttest.MintOperatorJWTExact(t, f, "", []string{permission.IdentityPermissions.Platform.ImpersonationManage}, false)
	lr := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", lister, nil)
	var sessions ports.ListImpersonationSessionsResponse
	if err := json.Unmarshal(lr.Body, &sessions); err != nil || lr.Status != http.StatusOK {
		t.Fatalf("list impersonation sessions: %d %s", lr.Status, lr.Body)
	}
	if len(sessions.Sessions) != 0 {
		t.Errorf("%d impersonation session(s) exist after zero-permission attempts, want none: %s", len(sessions.Sessions), lr.Body)
	}
}

// The reported Critical, in its minimal form: deactivate another tenant's user
// through the header as a platform member with no permissions.
func TestWiring_PlatformGates_DeactivateViaHeaderRefusedAndUniform(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	zero := hosttest.MintOperatorJWTExact(t, f, "", nil, false)
	v := f.RegisterAndLogin(t, "deactvictim")
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+v.MembershipID+"/departures", zero, ports.MarkUserLeftRequest{Reason: "gate test reason"}, hosttest.ScopeHdr(v.TenantID))
	if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_forbidden" {
		t.Fatalf("zero-permission member deactivate via header: %d %s, want 403 tenant_scope_forbidden", r.Status, r.Body)
	}
	f.AssertVictimIntact(t, "deactivate via header", v)
}

// A zero-permission member sending a foreign tenant in the header gets the SAME
// 403 whether the tenant exists, is unknown or is suspended: no enumeration oracle.
func TestWiring_PlatformGates_ScopeForbiddenIsUniform(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	zero := hosttest.MintOperatorJWTExact(t, f, "", nil, false)
	active := f.RegisterAndLogin(t, "unifactive")
	suspended := f.RegisterAndLogin(t, "unifsusp")
	su := f.MintPlatformTokenWith(t, nil, true)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+suspended.TenantID+"/suspend", su, ports.SuspendTenantRequest{Reason: "uniformity test"}); r.Status >= 300 {
		t.Fatalf("suspend fixture tenant: %d %s", r.Status, r.Body)
	}
	var want string
	for name, id := range map[string]string{"existing": active.TenantID, "unknown": hosttest.UnknownTenantID, "suspended": suspended.TenantID} {
		r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", zero, nil, hosttest.ScopeHdr(id))
		if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_forbidden" {
			t.Errorf("%s tenant: %d %s, want 403 tenant_scope_forbidden", name, r.Status, r.Body)
		}
		if want == "" {
			want = string(r.Body)
		} else if string(r.Body) != want {
			t.Errorf("%s tenant: body differs from the other cases (enumeration oracle): %s vs %s", name, r.Body, want)
		}
	}
}

// An operator holding exactly the right permission succeeds; the same holder
// of a DIFFERENT platform permission does not.
func TestWiring_PlatformGates_RightPermissionSucceeds(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	scope := p.Platform.TenantsView

	deact := hosttest.MintOperatorJWTExact(t, f, "", []string{scope, p.Platform.UsersManage}, false)
	v := f.RegisterAndLogin(t, "okdeact")
	m := f.CreateMember(t, v, "okdeactm") // a plain member: deactivating an owner needs platform.tenants.ownership
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", deact, ports.MarkUserLeftRequest{Reason: "gate test reason"}, hosttest.ScopeHdr(v.TenantID)); r.Status != http.StatusOK {
		t.Errorf("operator with platform.users.manage: %d %s, want 200", r.Status, r.Body)
	}

	susp := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Tenants.Suspend, p.Tenants.Activate}, false)
	w := f.RegisterAndLogin(t, "oksusp")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+w.TenantID+"/suspend", susp, ports.SuspendTenantRequest{Reason: "gate test reason"}); r.Status != http.StatusNoContent { // no tenants.view: committed, no body (ADR 0074)
		t.Errorf("operator with identity.tenants.suspend: %d %s, want 204", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+w.TenantID+"/activate", susp, nil); r.Status != http.StatusNoContent {
		t.Errorf("operator with identity.tenants.activate: %d %s, want 204", r.Status, r.Body)
	}

	users := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.UsersManage}, false)
	x := f.RegisterAndLogin(t, "okperson")
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/platform/persons/"+x.PersonID+"/profile", users, ports.UpdatePersonProfileRequest{FirstName: "Renamed", LastName: "Person"}); r.Status >= 300 {
		t.Errorf("operator with platform.users.manage updating person profile: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", users, ports.CreateImpersonationSessionRequest{TargetTenantID: x.TenantID, Reason: "ticket #2 gate test", DurationMinutes: 30}); r.Status != http.StatusForbidden {
		t.Errorf("platform.users.manage must not open impersonation: %d %s", r.Status, r.Body)
	}
	// Being allowed to edit tenants is not being allowed to become their admin.
	tenants := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.TenantsManage}, false)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", tenants, ports.CreateImpersonationSessionRequest{TargetTenantID: x.TenantID, Reason: "ticket #3 gate test", DurationMinutes: 30}); r.Status != http.StatusForbidden {
		t.Errorf("platform.tenants.manage without platform.impersonation.manage: impersonation create %d %s, want 403", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", tenants, nil); r.Status != http.StatusForbidden {
		t.Errorf("platform.tenants.manage without platform.impersonation.manage: impersonation list %d %s, want 403", r.Status, r.Body)
	}
	imp := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage}, false)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", imp, ports.CreateImpersonationSessionRequest{TargetTenantID: x.TenantID, Reason: "ticket #4 gate test", DurationMinutes: 30}); r.Status != http.StatusCreated {
		t.Errorf("platform.impersonation.manage impersonation create: %d %s, want 201", r.Status, r.Body)
	}
}

// tenant.admin of an ordinary tenant is not a platform actor: every platform
// route stays 403 (tenant.admin never implies platform-reserved names).
func TestWiring_PlatformGates_TenantAdminRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	admin := f.RegisterAndLogin(t, "gateadmin")
	victim := f.RegisterAndLogin(t, "gatevict2")
	for _, rt := range platformGateRoutes() {
		r := f.AuthedJSON(t, rt.method, rt.path(victim), admin.AccessToken, rt.body(victim))
		if r.Status != http.StatusForbidden {
			t.Errorf("%s as ordinary tenant.admin: %d %s, want 403", rt.name, r.Status, r.Body)
		}
	}
	f.AssertVictimIntact(t, "tenant.admin sweep", victim)
}
