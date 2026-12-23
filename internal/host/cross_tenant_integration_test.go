//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Cross-tenant + platform-gate end-to-end tests for the post-A.3 HTTP
// surface. Wires the FULL Identity Application against testcontainers
// Postgres + the real ServeMux via httptest, then exercises the
// security-critical paths that pure-unit tests cannot prove:
//
//   - Tenant A's JWT cannot read/write Tenant B's data
//     (RLS-enforced at the DB layer; tested through the actual
//     http handlers, not the repository).
//   - Tenant Admin cannot reach Platform-tier routes (403).
//   - Platform operator JWT bypasses the same-tenant gate.
//   - A person Active in a company cannot register another (ADR 0079: until adding opens).
//   - Impersonation session lifecycle + reason-too-short rejection.
//   - Stats endpoint reflects real DB state.
//
// Pattern follows http_flow_integration_test's testcontainers fixture
// + httptest.Server. One Postgres container per test (testcontainers-
// go default — fast enough at ~3s per fixture; isolation > shared-
// container speedup at this volume).

package host_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ----- Fixture --------------------------------------------------------------

// test name → *faketest.Faker

// ----- HTTP helpers ---------------------------------------------------------

// ----- Cross-tenant negatives (RLS + ownership gates) -----------------------

// TestHTTP_CrossTenant_TenantRouteRejectedAsForbidden — Tenant A admin
// hitting /api/v1/tenants/{tenantBId}/profile. The
// path-tenant gate (RequireTenantPermission) short-circuits at 403 BEFORE the
// repository sees the request — the JWT tenant_id claim doesn't
// match the URL path tenant.
func TestHTTP_CrossTenant_TenantRouteRejectedAsForbidden(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	tenantB := f.RegisterAndLogin(t, "globex")

	// Read attempt: A trying to read B → 403.
	read := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/tenants/"+tenantB.TenantID, tenantA.AccessToken, nil)
	if read.Status != http.StatusForbidden {
		t.Errorf("GET cross-tenant: status %d, want 403; body=%s", read.Status, read.Body)
	}
	// Write attempt: A trying to rename B → 403.
	write := f.AuthedJSON(t, http.MethodPatch,
		"/api/v1/tenants/"+tenantB.TenantID+"/profile",
		tenantA.AccessToken,
		ports.UpdateTenantProfileRequest{LegalName: "hijacked", DisplayName: "h"})
	if write.Status != http.StatusForbidden {
		t.Errorf("PATCH cross-tenant: status %d, want 403; body=%s", write.Status, write.Body)
	}
}

// TestHTTP_CrossTenant_UserRouteHiddenAsNotFound — Tenant A admin
// hitting /api/v1/users/{tenantBMembershipId}. Per security.md
// enumeration-safety: cross-tenant access collapses to 404 (RLS
// silently filters at the DB level; the handler can't distinguish
// "wrong tenant" from "doesn't exist").
func TestHTTP_CrossTenant_UserRouteHiddenAsNotFound(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	tenantB := f.RegisterAndLogin(t, "globex")

	read := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/users/"+tenantB.MembershipID, tenantA.AccessToken, nil)
	if read.Status != http.StatusNotFound {
		t.Errorf("GET cross-tenant user: status %d, want 404; body=%s", read.Status, read.Body)
	}
	if er := hosttest.DecodeError(t, read.Body); er.Error != ports.ErrCodeUserNotFound {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeUserNotFound)
	}

	patch := f.AuthedJSON(t, http.MethodPatch,
		"/api/v1/users/"+tenantB.MembershipID+"/profile",
		tenantA.AccessToken,
		ports.UpdateUserProfileRequest{Designation: "hijacked"})
	if patch.Status != http.StatusNotFound {
		t.Errorf("PATCH cross-tenant user: status %d, want 404; body=%s", patch.Status, patch.Body)
	}

	deact := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/users/"+tenantB.MembershipID+"/departures",
		tenantA.AccessToken,
		ports.MarkUserLeftRequest{Reason: "cross-tenant attack"})
	if deact.Status != http.StatusNotFound {
		t.Errorf("POST cross-tenant deactivate: status %d, want 404; body=%s", deact.Status, deact.Body)
	}

	// And confirm Tenant A's listing returns ONLY its own users
	// (not Tenant B's). This is the affirmative side of RLS — proves
	// LIST queries are correctly scoped.
	list := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", tenantA.AccessToken, nil)
	if list.Status != http.StatusOK {
		t.Fatalf("list users: status %d body %s", list.Status, list.Body)
	}
	var lr ports.ListUsersResponse
	if err := json.Unmarshal(list.Body, &lr); err != nil {
		t.Fatalf("list decode: %v", err)
	}
	if len(lr.Users) != 1 {
		t.Errorf("len(users) = %d, want 1 (only Tenant A's admin)", len(lr.Users))
	}
	for _, u := range lr.Users {
		if u.TenantID == tenantB.TenantID {
			t.Errorf("Tenant A's listing leaked Tenant B membership: %+v", u)
		}
	}
}

// TestHTTP_CrossTenant_RoleRouteHiddenAsNotFound — Tenant A trying to
// read or mutate Tenant B's roles. Same RLS-collapse-to-404 rule.
func TestHTTP_CrossTenant_RoleRouteHiddenAsNotFound(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	tenantB := f.RegisterAndLogin(t, "globex")

	// Tenant B creates a custom role.
	createInB := f.RoleWrite(t, http.MethodPost, "/api/v1/roles", tenantB.AccessToken,
		ports.CreateRoleRequest{Name: "B Custom Role", HierarchyLevel: 50})
	if createInB.Status != http.StatusCreated {
		t.Fatalf("create role in B: status %d body %s", createInB.Status, createInB.Body)
	}
	var bRole ports.RoleDto
	if err := json.Unmarshal(createInB.Body, &bRole); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Tenant A tries to read it → 404.
	read := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/roles/"+bRole.ID, tenantA.AccessToken, nil)
	if read.Status != http.StatusNotFound {
		t.Errorf("GET cross-tenant role: status %d, want 404; body=%s", read.Status, read.Body)
	}

	// Tenant A's own caller cannot write any role (LeadKart platform authority, ADR 0073 addendum): the
	// route gate answers 403 before the role is looked up, so there is nothing to hide.
	for _, verb := range []string{"deactivate", "reactivate"} {
		res := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles/"+bRole.ID+"/"+verb, tenantA.AccessToken, nil, hosttest.AsCompanyHdr)
		if res.Status != http.StatusForbidden {
			t.Errorf("company POST %s cross-tenant role: status %d, want 403 (the gate); body=%s", verb, res.Status, res.Body)
		}
	}
	// The platform operator scoped to tenant A reaches A's roles only: B's role is a 404 (a role is
	// never deleted, ADR 0073).
	for _, verb := range []string{"deactivate", "reactivate"} {
		res := f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+bRole.ID+"/"+verb, tenantA.AccessToken, nil)
		if res.Status != http.StatusNotFound {
			t.Errorf("operator scoped to A: POST %s on B's role: status %d, want 404; body=%s", verb, res.Status, res.Body)
		}
	}

	// Tenant A's listing must NOT include B's custom role. (System
	// defaults seeded per-tenant are local to A's tenant — those
	// rows are different identities even if they share a name.)
	list := f.AuthedJSON(t, http.MethodGet, "/api/v1/roles", tenantA.AccessToken, nil)
	if list.Status != http.StatusOK {
		t.Fatalf("list roles in A: status %d body %s", list.Status, list.Body)
	}
	var lr ports.ListRolesResponse
	if err := json.Unmarshal(list.Body, &lr); err != nil {
		t.Fatalf("list decode: %v", err)
	}
	for _, r := range lr.Roles {
		if r.ID == bRole.ID {
			t.Errorf("Tenant A's listing leaked Tenant B role %s", r.ID)
		}
	}
}

// TestHTTP_CrossTenant_SessionRevokeBlocked — DELETE
// /api/v1/auth/sessions/{familyId} for a session owned by another
// Person. Per security.md enumeration-safety: cross-Person revocation
// collapses to 404 (NOT 403 — defeats family-id enumeration via
// ownership probing).
func TestHTTP_CrossTenant_SessionRevokeBlocked(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	tenantB := f.RegisterAndLogin(t, "globex")

	// Tenant A's admin lists their sessions.
	listA := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tenantA.AccessToken, nil)
	if listA.Status != http.StatusOK {
		t.Fatalf("list sessions A: status %d body %s", listA.Status, listA.Body)
	}
	var sessA ports.ListSessionsResponse
	if err := json.Unmarshal(listA.Body, &sessA); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(sessA.Sessions) != 1 {
		t.Fatalf("expected 1 session for A, got %d", len(sessA.Sessions))
	}
	aFamilyID := sessA.Sessions[0].FamilyID

	// Tenant B tries to revoke Tenant A's family → 404 (ownership gate).
	revoke := f.AuthedJSON(t, http.MethodDelete,
		"/api/v1/auth/sessions/"+aFamilyID, tenantB.AccessToken, nil)
	if revoke.Status != http.StatusNotFound {
		t.Errorf("cross-Person revoke: status %d, want 404; body=%s", revoke.Status, revoke.Body)
	}

	// Tenant A's family must STILL be active (B's attempt was a no-op).
	listAAgain := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tenantA.AccessToken, nil)
	var sessA2 ports.ListSessionsResponse
	_ = json.Unmarshal(listAAgain.Body, &sessA2) // arch-test:ignore-err — best-effort decode; len assertion below catches body shape failures
	if len(sessA2.Sessions) != 1 {
		t.Errorf("Tenant A's session count after attack = %d, want 1", len(sessA2.Sessions))
	}
}

// ----- Platform-tier negatives (tenant Admin reaching operator routes) ------

// TestHTTP_PlatformGate_TenantAdminBlocked — every /api/v1/platform/...
// route MUST return 403 to a tenant-Admin token. Sweeps the most
// important platform endpoints in one test for breadth.
func TestHTTP_PlatformGate_TenantAdminBlocked(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")

	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"ListAllTenants", http.MethodGet, "/api/v1/platform/tenants", nil},
		{"GetPerson", http.MethodGet, "/api/v1/platform/persons/" + tenantA.PersonID, nil},
		{"ListPersonMemberships", http.MethodGet,
			"/api/v1/platform/persons/" + tenantA.PersonID + "/memberships", nil},
		{"GlobalSuspendPerson", http.MethodPost,
			"/api/v1/platform/persons/" + tenantA.PersonID + "/global-suspend",
			ports.GlobalSuspendPersonRequest{Reason: "this is a 10+ char reason"}},
		{"SuspendTenant", http.MethodPost,
			"/api/v1/tenants/" + tenantA.TenantID + "/suspend",
			ports.SuspendTenantRequest{Reason: "this is a 10+ char reason"}},
		{"PlatformStats", http.MethodGet, "/api/v1/platform/stats", nil},
		{"CreateImpersonationSession", http.MethodPost,
			"/api/v1/platform/impersonation/sessions",
			ports.CreateImpersonationSessionRequest{
				TargetTenantID: tenantA.TenantID,
				Reason:         "diagnostic: cross-tenant audit work",
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resp := f.AuthedJSON(t, c.method, c.path, tenantA.AccessToken, c.body)
			if resp.Status != http.StatusForbidden {
				t.Errorf("%s %s: status %d, want 403; body=%s",
					c.method, c.path, resp.Status, resp.Body)
			}
		})
	}
}

// TestHTTP_Auth_NoToken_Returns401 — authenticated routes without a
// Bearer token return 401, not 404 or 200.
func TestHTTP_Auth_NoToken_Returns401(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	cases := []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v1/users"},
		{http.MethodGet, "/api/v1/roles"},
		{http.MethodGet, "/api/v1/auth/sessions"},
		{http.MethodGet, "/api/v1/platform/tenants"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			t.Parallel()
			resp := f.AuthedJSON(t, c.method, c.path, "", nil)
			if resp.Status != http.StatusUnauthorized {
				t.Errorf("status: got %d, want 401; body=%s", resp.Status, resp.Body)
			}
		})
	}
}

// ----- Platform happy paths -------------------------------------------------

// TestHTTP_PlatformOperator_BypassesTenantGate — a Platform-tier token
// can read/mutate any tenant's resources via /api/v1/tenants/{id}/...
// routes. This is the "is_platform=true" bypass the
// path-tenant gate (RequireTenantPermission) honours.
func TestHTTP_PlatformOperator_BypassesTenantGate(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	// Lifecycle routes name their own permissions (identity.tenants.suspend /
	// activate): platform-tenant membership alone no longer opens them.
	platformTok := f.MintPlatformTokenWith(t, []string{
		permission.IdentityPermissions.Tenants.Suspend, permission.IdentityPermissions.Tenants.Activate,
	}, false)

	// Read any tenant.
	read := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/tenants/"+tenantA.TenantID, platformTok, nil)
	if read.Status != http.StatusOK {
		t.Errorf("Platform GET tenant: status %d, want 200; body=%s", read.Status, read.Body)
	}

	// Suspend any tenant (Platform-only route).
	suspend := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/tenants/"+tenantA.TenantID+"/suspend",
		platformTok,
		ports.SuspendTenantRequest{Reason: "compliance hold 2026-05-07"})
	if suspend.Status != http.StatusOK {
		t.Errorf("Platform suspend: status %d, want 200; body=%s", suspend.Status, suspend.Body)
	}

	// Activate again — round-trip lifecycle.
	activate := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/tenants/"+tenantA.TenantID+"/activate",
		platformTok, nil)
	if activate.Status != http.StatusOK {
		t.Errorf("Platform activate: status %d, want 200; body=%s", activate.Status, activate.Body)
	}
}

// TestHTTP_PlatformOperator_ListsAllTenants — operator's
// /api/v1/platform/tenants returns BOTH tenants (cross-tenant view).
func TestHTTP_PlatformOperator_ListsAllTenants(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	tenantB := f.RegisterAndLogin(t, "globex")
	platformTok := f.MintPlatformToken(t, "")

	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/tenants", platformTok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list all tenants: status %d body %s", resp.Status, resp.Body)
	}
	var lr ports.ListAllTenantsResponse
	if err := json.Unmarshal(resp.Body, &lr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	seenA, seenB := false, false
	for _, t := range lr.Tenants {
		if t.ID == tenantA.TenantID {
			seenA = true
		}
		if t.ID == tenantB.TenantID {
			seenB = true
		}
	}
	if !seenA || !seenB {
		t.Errorf("ListAllTenants missing one of the registered tenants: seenA=%v seenB=%v", seenA, seenB)
	}
}

// TestHTTP_PlatformStats_ReflectsState — counts match the registered
// tenants + memberships.
//
// Per-helper contribution to the stats counters (encoded as a contract
// the helpers + assertions share, not magic numbers in the test body):
//
//	registerAndLogin → +1 tenant, +1 person, +1 active membership
//	mintPlatformToken → +1 person (the synthetic operator Person);
//	                    no tenant, no membership (TenantID claim is
//	                    synthetic, no DB row)
func TestHTTP_PlatformStats_ReflectsState(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	admins := []hosttest.RegisteredTenant{
		f.RegisterAndLogin(t, "acme"),
		f.RegisterAndLogin(t, "globex"),
	}
	operators := []string{f.MintPlatformToken(t, "")}

	// Each minted operator is a real person who is the admin of a company of their own
	// (mintOperatorJWTExact: a session needs a family and a login, ADR 0079 amendment).
	wantTenants := len(admins) + len(operators)
	wantPersons := len(admins) + len(operators)
	wantActiveMemberships := len(admins) + len(operators)

	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/stats", operators[0], nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("stats: status %d body %s", resp.Status, resp.Body)
	}
	var stats ports.PlatformStatsResponse
	if err := json.Unmarshal(resp.Body, &stats); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if stats.TenantsTotal != wantTenants {
		t.Errorf("TenantsTotal = %d, want %d (registerAndLogin × %d + mintPlatformToken × %d)",
			stats.TenantsTotal, wantTenants, len(admins), len(operators))
	}
	if stats.PersonsTotal != wantPersons {
		t.Errorf("PersonsTotal = %d, want %d (registerAndLogin × %d + mintPlatformToken × %d)",
			stats.PersonsTotal, wantPersons, len(admins), len(operators))
	}
	if stats.MembershipsActive != wantActiveMemberships {
		t.Errorf("MembershipsActive = %d, want %d (registerAndLogin × %d + mintPlatformToken × %d)",
			stats.MembershipsActive, wantActiveMemberships, len(admins), len(operators))
	}
}

// ----- Registering with an email Active elsewhere ------------------------------

// TestHTTP_RegisterTenant_OwnerActiveElsewhereGetsALoginThere — registering a SECOND tenant
// with an admin email that already has an Active membership makes that person its owner with a
// login of the new company's (ADR 0079 amendment, 2026-12-09): the typed admin password signs in
// to the new company alone (to be changed), and the person's own password still to acme alone.
func TestHTTP_RegisterTenant_OwnerActiveElsewhereGetsALoginThere(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")

	suffix := ids.NewV7().String()[len(ids.NewV7().String())-8:]
	typed := "Different-Password-Still-9!"
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants", f.MintPlatformTokenWith(t, nil, true), ports.RegisterTenantRequest{
		Slug:           "globex-" + suffix,
		LegalName:      "Globex Pharma Pvt Ltd",
		DisplayName:    "Globex",
		AdminEmail:     tenantA.Email, // Active in acme
		AdminPassword:  typed,
		AdminFirstName: "Globex",
		AdminLastName:  "Admin",
	})
	f.WantStatus(t, "register a company for an owner Active elsewhere", resp, http.StatusCreated)
	got := hosttest.DecodeInto[ports.RegisterTenantResponse](t, resp.Body)
	if got.PersonID != tenantA.PersonID {
		t.Fatalf("registration: person %s, want acme's owner %s", got.PersonID, tenantA.PersonID)
	}
	if inGlobex := f.RawLogin(t, tenantA.Email, typed); hosttest.TenantOfToken(t, inGlobex.AccessToken) != got.TenantID || !inGlobex.MustChangePassword {
		t.Fatalf("the typed admin password signed in to %s (must change %v), want globex %s and a forced change",
			hosttest.TenantOfToken(t, inGlobex.AccessToken), inGlobex.MustChangePassword, got.TenantID)
	}
	if inAcme := f.RawLogin(t, tenantA.Email, tenantA.Password); hosttest.TenantOfToken(t, inAcme.AccessToken) != tenantA.TenantID {
		t.Fatalf("the owner's own password signed in to %s, want acme %s", hosttest.TenantOfToken(t, inAcme.AccessToken), tenantA.TenantID)
	}
}

// ----- Self-service positives (sanity that authentic happy paths work) ------

// TestHTTP_TenantAdmin_SelfServicePath — Admin reads + updates own
// tenant + own memberships + lists own roles. Affirmative path that
// proves the new endpoints work end-to-end through real DB +
// adapter, not just unit-test fakes.
func TestHTTP_TenantAdmin_SelfServicePath(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")

	// GET own tenant.
	read := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/tenants/"+tenantA.TenantID, tenantA.AccessToken, nil)
	if read.Status != http.StatusOK {
		t.Fatalf("GET own tenant: %d body %s", read.Status, read.Body)
	}

	// PATCH profile.
	patch := f.AuthedJSON(t, http.MethodPatch,
		"/api/v1/tenants/"+tenantA.TenantID+"/profile",
		tenantA.AccessToken,
		ports.UpdateTenantProfileRequest{
			LegalName: "Acme Renamed Pvt Ltd", DisplayName: "Acme R",
		})
	if patch.Status != http.StatusOK {
		t.Errorf("PATCH profile: %d body %s", patch.Status, patch.Body)
	}

	// GET own membership.
	getU := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/users/"+tenantA.MembershipID, tenantA.AccessToken, nil)
	if getU.Status != http.StatusOK {
		t.Errorf("GET own membership: %d body %s", getU.Status, getU.Body)
	}

	// PATCH own profile.
	patchU := f.AuthedJSON(t, http.MethodPatch,
		"/api/v1/users/"+tenantA.MembershipID+"/profile",
		tenantA.AccessToken,
		ports.UpdateUserProfileRequest{
			Designation: "Founder", Department: "Executive",
		})
	if patchU.Status != http.StatusOK {
		t.Errorf("PATCH own profile: %d body %s", patchU.Status, patchU.Body)
	}

	// GET roles list.
	roles := f.AuthedJSON(t, http.MethodGet, "/api/v1/roles", tenantA.AccessToken, nil)
	if roles.Status != http.StatusOK {
		t.Errorf("GET roles: %d body %s", roles.Status, roles.Body)
	}
}

// ----- Impersonation lifecycle ----------------------------------------------

// TestHTTP_Impersonation_Lifecycle — create + list + end. Single
// operator, single session.
func TestHTTP_Impersonation_Lifecycle(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	platformTok := f.MintPlatformToken(t, "")

	create := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/platform/impersonation/sessions",
		platformTok,
		ports.CreateImpersonationSessionRequest{
			TargetTenantID:  tenantA.TenantID,
			Reason:          "diagnostic: investigating ticket TICKET-1234",
			DurationMinutes: 30,
		})
	if create.Status != http.StatusCreated {
		t.Fatalf("create: %d body %s", create.Status, create.Body)
	}
	var cr ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(create.Body, &cr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cr.SessionID == "" {
		t.Fatal("empty session id")
	}

	// List — must include this session.
	list := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/platform/impersonation/sessions", platformTok, nil)
	if list.Status != http.StatusOK {
		t.Fatalf("list: %d body %s", list.Status, list.Body)
	}
	var lr ports.ListImpersonationSessionsResponse
	if err := json.Unmarshal(list.Body, &lr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	found := false
	for _, s := range lr.Sessions {
		if s.SessionID == cr.SessionID {
			found = true
			if s.TargetTenantID != tenantA.TenantID {
				t.Errorf("TargetTenantID = %q, want %q", s.TargetTenantID, tenantA.TenantID)
			}
		}
	}
	if !found {
		t.Errorf("session %s not in list", cr.SessionID)
	}

	// End.
	end := f.AuthedJSON(t, http.MethodDelete,
		"/api/v1/platform/impersonation/sessions/"+cr.SessionID, platformTok, nil)
	if end.Status != http.StatusNoContent {
		t.Errorf("end: %d body %s", end.Status, end.Body)
	}

	// Listing again — empty.
	list2 := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/platform/impersonation/sessions", platformTok, nil)
	var lr2 ports.ListImpersonationSessionsResponse
	_ = json.Unmarshal(list2.Body, &lr2) // arch-test:ignore-err — best-effort decode; loop below tolerates empty slice
	for _, s := range lr2.Sessions {
		if s.SessionID == cr.SessionID {
			t.Error("ended session still appears in list")
		}
	}
}

// TestHTTP_Impersonation_RejectsShortReason — reason < 10 chars
// must fail at 422 impersonation_invalid per the session VO's
// audit gate.
func TestHTTP_Impersonation_RejectsShortReason(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	platformTok := f.MintPlatformToken(t, "")

	resp := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/platform/impersonation/sessions",
		platformTok,
		ports.CreateImpersonationSessionRequest{
			TargetTenantID: tenantA.TenantID,
			Reason:         "short",
		})
	if resp.Status != http.StatusUnprocessableEntity {
		t.Errorf("status: got %d, want 422; body=%s", resp.Status, resp.Body)
	}
	er := hosttest.DecodeError(t, resp.Body)
	if er.Error != ports.ErrCodeImpersonationInvalid {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeImpersonationInvalid)
	}
}

// TestHTTP_Impersonation_OperatorIsolation — operator A creates a
// session; operator B lists their own → does NOT see A's session.
func TestHTTP_Impersonation_OperatorIsolation(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	operatorA := f.MintPlatformToken(t, ids.NewV7().String())
	operatorB := f.MintPlatformToken(t, ids.NewV7().String())

	// A creates a session.
	create := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/platform/impersonation/sessions",
		operatorA,
		ports.CreateImpersonationSessionRequest{
			TargetTenantID: tenantA.TenantID,
			Reason:         "diagnostic: legitimate work session",
		})
	if create.Status != http.StatusCreated {
		t.Fatalf("create: %d body %s", create.Status, create.Body)
	}
	var cr ports.CreateImpersonationSessionResponse
	_ = json.Unmarshal(create.Body, &cr) // arch-test:ignore-err — best-effort decode; create.status checked above

	// B lists their sessions — must not see A's.
	list := f.AuthedJSON(t, http.MethodGet,
		"/api/v1/platform/impersonation/sessions", operatorB, nil)
	if list.Status != http.StatusOK {
		t.Fatalf("list: %d body %s", list.Status, list.Body)
	}
	var lr ports.ListImpersonationSessionsResponse
	_ = json.Unmarshal(list.Body, &lr) // arch-test:ignore-err — best-effort decode; list.status checked above
	for _, s := range lr.Sessions {
		if s.SessionID == cr.SessionID {
			t.Errorf("operator B saw operator A's session %s", s.SessionID)
		}
	}
}

// ----- Auth flow negatives --------------------------------------------------

// TestHTTP_ChangePassword_RejectsWrongCurrent — authenticated, but
// supplies wrong current password → 401 incorrect_current_password.
func TestHTTP_ChangePassword_RejectsWrongCurrent(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")

	resp := f.AuthedJSON(t, http.MethodPost,
		"/api/v1/auth/change-password", tenantA.AccessToken,
		ports.ChangePasswordRequest{
			CurrentPassword: "totally-wrong-password",
			NewPassword:     "Tr0ub4dor&3-newly-strong",
		})
	if resp.Status != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401; body=%s", resp.Status, resp.Body)
	}
	er := hosttest.DecodeError(t, resp.Body)
	if er.Error != ports.ErrCodeIncorrectCurrentPassword {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeIncorrectCurrentPassword)
	}
}

// TestHTTP_EmailLinkRoutesAreGone — ADR 0078: no emailed-link flow is served any
// more (a forgotten password is an admin reset, an email change an approved
// request); the four routes are unknown.
func TestHTTP_EmailLinkRoutesAreGone(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	for _, path := range []string{
		"/api/v1/auth/request-password-reset",
		"/api/v1/auth/reset-password",
		"/api/v1/auth/request-email-change",
		"/api/v1/auth/confirm-email-change",
	} {
		resp := f.PostJSON(t, path, map[string]string{"email": "someone@nowhere.test", "token": "x", "new_password": "x", "new_email": "x@nowhere.test"})
		if resp.Status != http.StatusNotFound {
			t.Errorf("POST %s: status %d, want 404; body=%s", path, resp.Status, resp.Body)
		}
	}
}

// The session's access token is a bearer secret: the stored answer of the command keeps the
// session id alone (ADR 0068).
func TestHTTP_Impersonation_AccessTokenIsNeverStored(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	tenantA := f.RegisterAndLogin(t, "acme")
	platformTok := f.MintPlatformToken(t, "")
	commandID := ids.NewV7().String()
	send := func() hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", platformTok,
			ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: "diagnostic: ticket TICKET-1234", DurationMinutes: 30},
			map[string]string{"X-Command-Id": commandID})
	}

	first := send()
	if first.Status != http.StatusCreated {
		t.Fatalf("create: %d body %s", first.Status, first.Body)
	}
	var created ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(first.Body, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	replay := send()

	if want := `{"session_id":"` + created.SessionID + `"}`; replay.Status != http.StatusCreated || string(replay.Body) != want {
		t.Errorf("replay: %d %s, want 201 %s", replay.Status, replay.Body, want)
	}
	// and what is stored, not only what is replayed, holds no token
	stored := f.StoredAnswer(t, "/api/v1/platform/impersonation/sessions", platformTok, commandID,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: "diagnostic: ticket TICKET-1234", DurationMinutes: 30})
	if strings.Contains(string(stored.ResponseBody), created.AccessToken) || string(stored.ResponseBody) != `{"session_id":"`+created.SessionID+`"}` {
		t.Errorf("stored answer = %s, want the session id alone", stored.ResponseBody)
	}
}
