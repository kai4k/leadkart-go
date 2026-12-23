//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// ADR 0039 / ADR 0068 D7: X-Tenant-Id operator scope selection end to end
// against real Postgres (RLS) and the real mux.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

func roleTenantIDs(t *testing.T, body []byte) []string {
	t.Helper()
	var lr ports.ListRolesResponse
	if err := json.Unmarshal(body, &lr); err != nil {
		t.Fatalf("decode roles: %v", err)
	}
	out := make([]string, 0, len(lr.Roles))
	for _, r := range lr.Roles {
		out = append(out, r.TenantID)
	}
	return out
}

func TestHTTP_TenantScope_HeaderForOperatorsOnly(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "scopea")
	b := f.RegisterAndLogin(t, "scopeb")
	op := f.MintPlatformTokenWith(t, nil, true)

	// RLS proof: the operator's effective tenant reaches set_config('app.tenant_id').
	resp := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, hosttest.ScopeHdr(a.TenantID))
	if got := hosttest.UserIDs(t, resp.Body); resp.Status != http.StatusOK || !slices.Contains(got, a.MembershipID) || slices.Contains(got, b.MembershipID) {
		t.Fatalf("operator scoped to A must list exactly A's users: %d %s", resp.Status, resp.Body)
	}
	resp = f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, hosttest.ScopeHdr(b.TenantID))
	if got := hosttest.UserIDs(t, resp.Body); resp.Status != http.StatusOK || !slices.Contains(got, b.MembershipID) || slices.Contains(got, a.MembershipID) {
		t.Fatalf("operator scoped to B must list exactly B's users: %d %s", resp.Status, resp.Body)
	}
	// No header: the operator's own (synthetic platform) tenant — neither A nor B.
	resp = f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, nil)
	if got := hosttest.UserIDs(t, resp.Body); resp.Status != http.StatusOK || slices.Contains(got, a.MembershipID) || slices.Contains(got, b.MembershipID) {
		t.Fatalf("operator without header must stay in own tenant: %d %s", resp.Status, resp.Body)
	}
	// Roles list follows the same effective tenant.
	resp = f.DoWithHeaders(t, http.MethodGet, "/api/v1/roles", op, nil, hosttest.ScopeHdr(b.TenantID))
	rt := roleTenantIDs(t, resp.Body)
	if resp.Status != http.StatusOK || len(rt) == 0 || slices.ContainsFunc(rt, func(id string) bool { return id != b.TenantID }) {
		t.Fatalf("operator scoped to B must list only B's roles: %d %s", resp.Status, resp.Body)
	}

	// Validation.
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, hosttest.ScopeHdr(hosttest.UnknownTenantID)); r.Status != http.StatusNotFound || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_found" {
		t.Errorf("unknown tenant: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, hosttest.ScopeHdr("not-a-uuid")); r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "invalid_tenant_scope" {
		t.Errorf("malformed: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/tenants/"+b.TenantID, op, nil, hosttest.ScopeHdr(a.TenantID)); r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_conflict" {
		t.Errorf("path/header conflict: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/tenants/"+b.TenantID, op, nil, hosttest.ScopeHdr(b.TenantID)); r.Status != http.StatusOK {
		t.Errorf("header equal to path: %d %s", r.Status, r.Body)
	}

	// Tenant users: header is IGNORED, never honoured, never an error.
	resp = f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", b.AccessToken, nil, hosttest.ScopeHdr(a.TenantID))
	if got := hosttest.UserIDs(t, resp.Body); resp.Status != http.StatusOK || slices.Contains(got, a.MembershipID) || !slices.Contains(got, b.MembershipID) {
		t.Errorf("tenant user header must be ignored: %d %s", resp.Status, resp.Body)
	}
	resp = f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", b.AccessToken, nil, hosttest.ScopeHdr("not-a-uuid"))
	if resp.Status != http.StatusOK {
		t.Errorf("tenant user malformed header must be ignored: %d %s", resp.Status, resp.Body)
	}
	resp = f.DoWithHeaders(t, http.MethodGet, "/api/v1/roles", b.AccessToken, nil, hosttest.ScopeHdr(a.TenantID))
	if rt := roleTenantIDs(t, resp.Body); resp.Status != http.StatusOK || slices.ContainsFunc(rt, func(id string) bool { return id != b.TenantID }) {
		t.Errorf("tenant user roles must stay in own tenant: %d %s", resp.Status, resp.Body)
	}

	// Writes land in the scoped tenant.
	created := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users", op,
		ports.CreateUserRequest{Email: "scoped-new@http.test", Password: "Tulip-Fog-2026!x", FirstName: "Scoped", LastName: "User"}, hosttest.ScopeHdr(a.TenantID))
	if created.Status != http.StatusCreated {
		t.Fatalf("operator create in A: %d %s", created.Status, created.Body)
	}
	var cu ports.CreateUserResponse
	if err := json.Unmarshal(created.Body, &cu); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	role := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", op, ports.CreateRoleRequest{Name: "Scoped Role", HierarchyLevel: 50}, hosttest.ScopeHdr(a.TenantID))
	if role.Status != http.StatusCreated {
		t.Fatalf("operator create role in A: %d %s", role.Status, role.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/roles", a.AccessToken, nil, nil); !strings.Contains(string(r.Body), "Scoped Role") {
		t.Errorf("scoped role not visible to tenant A: %s", r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/roles", b.AccessToken, nil, nil); strings.Contains(string(r.Body), "Scoped Role") {
		t.Errorf("role created under scope A leaked into tenant B")
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", a.AccessToken, nil, nil); !slices.Contains(hosttest.UserIDs(t, r.Body), cu.MembershipID) {
		t.Errorf("created user not visible to tenant A's own admin")
	}
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", b.AccessToken, nil, nil); slices.Contains(hosttest.UserIDs(t, r.Body), cu.MembershipID) {
		t.Errorf("user created under scope A leaked into tenant B")
	}
}

// An operator without the platform.users.view equivalent is denied even with
// the header, and a tenant-plane grant in the operator's own tenant does not
// carry into the scoped tenant.
func TestHTTP_TenantScope_AuthorisationEvaluatedInScopedTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "scopeauth")
	p := permission.IdentityPermissions
	noView := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Meta.TenantAdmin, p.Users.View}, false)
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", noView, nil, hosttest.ScopeHdr(a.TenantID)); r.Status != http.StatusForbidden {
		t.Errorf("operator without platform.users.view must get 403 under scope: %d %s", r.Status, r.Body)
	}
	withView := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView}, false)
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", withView, nil, hosttest.ScopeHdr(a.TenantID)); r.Status != http.StatusOK {
		t.Errorf("operator with platform.users.view must read scoped tenant: %d %s", r.Status, r.Body)
	}
	// Capabilities ignores the header: it reports the caller's own claims.
	r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/auth/me/capabilities", withView, nil, hosttest.ScopeHdr(a.TenantID))
	var caps ports.CapabilitiesDto
	if err := json.Unmarshal(r.Body, &caps); err != nil || r.Status != http.StatusOK || caps.TenantID == a.TenantID {
		t.Errorf("capabilities must ignore the header: %d %s", r.Status, r.Body)
	}
}

// Cross-module proof (inventory): the operator's effective tenant reaches
// another module's port and its RLS-scoped repository for READS. Writes under a
// foreign header are read-only (tenant_scope_read_only), so the product is
// created by tenant A's own admin.
func TestHTTP_TenantScope_InventoryActsInScopedTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "scopeinva")
	b := f.RegisterAndLogin(t, "scopeinvb")
	op := f.MintPlatformTokenWith(t, nil, true)

	created := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", a.AccessToken, invports.CreateProductRequest{
		SKU: "SCOPE-001", Name: "Scoped Tablet", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: hosttest.HTTPRate(t, f, a.AccessToken, 500),
	})
	if created.Status != http.StatusCreated {
		t.Fatalf("tenant A admin create product: %d %s", created.Status, created.Body)
	}
	list := func(token string, hdr map[string]string) invports.ListProductsResponse {
		r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/inventory/products", token, nil, hdr)
		if r.Status != http.StatusOK {
			t.Fatalf("list products: %d %s", r.Status, r.Body)
		}
		var lr invports.ListProductsResponse
		if err := json.Unmarshal(r.Body, &lr); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return lr
	}
	if lr := list(a.AccessToken, nil); len(lr.Items) != 1 || lr.Items[0].TenantID != a.TenantID {
		t.Errorf("product must belong to tenant A: %+v", lr.Items)
	}
	if lr := list(b.AccessToken, nil); len(lr.Items) != 0 {
		t.Errorf("tenant B must not see A's product: %+v", lr.Items)
	}
	if lr := list(op, hosttest.ScopeHdr(a.TenantID)); len(lr.Items) != 1 {
		t.Errorf("operator scoped to A must see A's product: %+v", lr.Items)
	}
	if lr := list(op, hosttest.ScopeHdr(b.TenantID)); len(lr.Items) != 0 {
		t.Errorf("operator scoped to B must not see A's product: %+v", lr.Items)
	}
}
