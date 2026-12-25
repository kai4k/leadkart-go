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

// ----- Platform-tier negatives (tenant Admin reaching operator routes) ------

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

// ----- Registering with an email Active elsewhere ------------------------------

// ----- Self-service positives (sanity that authentic happy paths work) ------

// ----- Impersonation lifecycle ----------------------------------------------

// ----- Auth flow negatives --------------------------------------------------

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
