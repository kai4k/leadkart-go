//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// X-Tenant-Id coverage matrix (ADR 0039 / ADR 0068 D7): non-super operators,
// tenant users, impersonation tokens and cross-module scoped reads/writes,
// end to end against real Postgres and the real mux.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A NON-super operator holding only platform.users.manage / platform.roles.manage
// performs identity writes in the scoped tenant through the platform equivalents.
//
// Grant authority is the rank-hierarchy plan's (ADR 0069): the exempt-operator
// ceiling is tenant.admin and everything it implies.
func TestHTTP_TenantScope_NonSuperOperatorIdentityWrites(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "scopenonsuper")
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{
		p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.RolesView, p.Platform.RolesManage,
	}, false)

	created := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users", op,
		ports.CreateUserRequest{Email: "nonsuper-new@http.test", Password: "NonSuper-User-2026!", FirstName: "Non", LastName: "Super"}, hosttest.ScopeHdr(b.TenantID))
	if created.Status != http.StatusCreated {
		t.Fatalf("non-super operator create user in B: %d %s", created.Status, created.Body)
	}
	var cu ports.CreateUserResponse
	if err := json.Unmarshal(created.Body, &cu); err != nil {
		t.Fatalf("decode: %v", err)
	}
	roleResp := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", op, ports.CreateRoleRequest{Name: "Empty Role", HierarchyLevel: 50}, hosttest.ScopeHdr(b.TenantID))
	if roleResp.Status != http.StatusCreated {
		t.Fatalf("non-super operator create role in B: %d %s", roleResp.Status, roleResp.Body)
	}
	emptyRoleID := f.RoleIDByName(t, b.AccessToken, "Empty Role")

	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+cu.MembershipID+"/roles", op,
		ports.AssignUserRoleRequest{RoleID: emptyRoleID}, hosttest.ScopeHdr(b.TenantID)); r.Status != http.StatusOK {
		t.Errorf("assigning a role with no extra permissions: %d %s", r.Status, r.Body)
	}
	// ADR 0069 R3/R6: an exempt operator (platform.users.manage or
	// platform.roles.manage, slug-anchored, acting in ANOTHER tenant) is exempt from
	// rank and its grant ceiling is everything tenant.admin implies, so the role
	// below, which a bare identity-only ceiling used to refuse, is assignable.
	salesExec := f.RoleIDByName(t, b.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+cu.MembershipID+"/roles", op,
		ports.AssignUserRoleRequest{RoleID: salesExec}, hosttest.ScopeHdr(b.TenantID))
	if r.Status != http.StatusOK {
		t.Errorf("exempt operator assigns a role holding non-identity permissions: %d %s, want 200", r.Status, r.Body)
	}
}

// Tenant registration needs platform.tenants.create on top of the platform
// anchor: a non-super operator without it is 403.
func TestHTTP_TenantScope_RegisterTenantNeedsCreatePermission(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.TenantsManage, p.Platform.UsersManage}, false)
	r := f.Do(t, http.MethodPost, "/api/v1/tenants", op, ports.RegisterTenantRequest{
		Slug: "no-create-perm", LegalName: "No Create Pvt Ltd", DisplayName: "No Create",
		AdminEmail: "admin@no-create.test", AdminPassword: "Correct-Horse-Battery-9!", AdminFirstName: "No", AdminLastName: "Create",
	})
	if r.Status != http.StatusForbidden {
		t.Fatalf("operator without platform.tenants.create: %d %s", r.Status, r.Body)
	}
}

// A tenant user's header is ignored on a WRITE too: the member lands in their own
// tenant and never in the tenant the header names. (A member is the vehicle because a company
// no longer writes roles: owner ruling 2026-11-25.)
func TestHTTP_TenantScope_TenantUserHeaderIgnoredOnWrite(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "ignwa")
	b := f.RegisterAndLogin(t, "ignwb")
	const email = "header-ignored@http.test"
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: email, Password: "Member-Pass-2026!hdr", FirstName: "Header", LastName: "Ignored"}, hosttest.ScopeHdr(a.TenantID))
	if r.Status != http.StatusCreated {
		t.Fatalf("tenant user write with foreign header: %d %s", r.Status, r.Body)
	}
	var inB, inA bool
	for _, tok := range []struct {
		token string
		dst   *bool
	}{{b.AccessToken, &inB}, {a.AccessToken, &inA}} {
		lr := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", tok.token, nil)
		var users ports.ListUsersResponse
		if err := json.Unmarshal(lr.Body, &users); err != nil {
			t.Fatalf("decode users: %v", err)
		}
		*tok.dst = slices.ContainsFunc(users.Users, func(x ports.UserDto) bool { return x.Email == email })
	}
	if !inB || inA {
		t.Errorf("member must land in the caller's own tenant only: inB=%v inA=%v", inB, inA)
	}
}

// An impersonation token (act claim, aud=leadkart-impersonation) is never an
// operator for scope purposes: the header is ignored and the request stays in
// the session's tenant.
func TestHTTP_TenantScope_ImpersonationTokenHeaderIgnored(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "impa")
	b := f.RegisterAndLogin(t, "impb")
	platformTok := f.MintPlatformToken(t, "")
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", platformTok, ports.CreateImpersonationSessionRequest{
		TargetTenantID: a.TenantID, Reason: "ticket #4321 — scope header http", DurationMinutes: 30,
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create session: %d %s", resp.Status, resp.Body)
	}
	var session ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(resp.Body, &session); err != nil {
		t.Fatalf("decode: %v", err)
	}

	for _, hdr := range []string{b.TenantID, hosttest.UnknownTenantID, "not-a-uuid"} {
		r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", session.AccessToken, nil, hosttest.ScopeHdr(hdr))
		got := hosttest.UserIDs(t, r.Body)
		if r.Status != http.StatusOK || !slices.Contains(got, a.MembershipID) || slices.Contains(got, b.MembershipID) {
			t.Errorf("impersonation token with header %q must stay in tenant A: %d %s", hdr, r.Status, r.Body)
		}
	}
}

// Cross-module proof (orders): a scoped operator reads in the scoped tenant
// (writes are read-only under a foreign header, so tenant A's own admin creates
// the quotation); the data is invisible to the other tenant (RLS).
func TestHTTP_TenantScope_OrdersScopedRead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "scopeorda")
	b := f.RegisterAndLogin(t, "scopeordb")
	op := f.MintPlatformTokenWith(t, nil, true)

	created := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", a.AccessToken, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, a.AccessToken), Items: hosttest.OrdersSampleItems(t, f, a.AccessToken), Note: "scoped quote",
	})
	if created.Status != http.StatusCreated {
		t.Fatalf("tenant A admin create quotation: %d %s", created.Status, created.Body)
	}
	var cq ordersports.CreateQuotationResponse
	if err := json.Unmarshal(created.Body, &cq); err != nil {
		t.Fatalf("decode: %v", err)
	}
	path := "/api/v1/orders/quotations/" + cq.QuotationID
	if r := f.DoWithHeaders(t, http.MethodGet, path, op, nil, hosttest.ScopeHdr(a.TenantID)); r.Status != http.StatusOK {
		t.Errorf("scoped read in A: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, path, a.AccessToken, nil); r.Status != http.StatusOK {
		t.Errorf("tenant A's own admin must see the quotation: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodGet, path, op, nil, hosttest.ScopeHdr(b.TenantID)); r.Status != http.StatusNotFound {
		t.Errorf("scoped to B must not see A's quotation: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, path, b.AccessToken, nil); r.Status != http.StatusNotFound {
		t.Errorf("tenant B must not see A's quotation: %d %s", r.Status, r.Body)
	}
}
