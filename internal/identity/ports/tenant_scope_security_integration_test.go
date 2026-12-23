//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// X-Tenant-Id per-route scope policy end to end (ADR 0039 / ADR 0068 D7):
// routes that must reject, ignore, or conflict-check the operator scope header.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// A platform-tenant member WITHOUT operator permissions and a proper operator
// both get 403 tenant_scope_not_supported when they try to decide a tenant-B
// user's permission request through X-Tenant-Id; nothing changes.
func TestHTTP_TenantScope_PermissionRequestsRejectScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "scopepr")
	memberToken, reqID, memberID := f.PendingRequestIn(t, b, "requester")

	plainPlatformMember := hosttest.MintOperatorJWTExact(t, f, "", nil, false)
	operator := f.MintPlatformTokenWith(t, nil, true)

	for name, token := range map[string]string{"platform member without permissions": plainPlatformMember, "operator": operator} {
		for _, action := range []struct {
			verb string
			body any
		}{
			{"approve", ports.ApprovePermissionRequestRequest{DecisionReason: "ok"}},
			{"deny", ports.DenyPermissionRequestRequest{DecisionReason: "no"}},
		} {
			r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/permission-requests/"+reqID+"/"+action.verb, token, action.body, hosttest.ScopeHdr(b.TenantID))
			if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_supported" {
				t.Errorf("%s %s under scope: %d %s", name, action.verb, r.Status, r.Body)
			}
		}
		// Reads under scope are rejected too (the whole route family).
		if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/permission-requests/"+reqID, token, nil, hosttest.ScopeHdr(b.TenantID)); r.Status != http.StatusForbidden {
			t.Errorf("%s get under scope: %d %s", name, r.Status, r.Body)
		}
	}

	// Still pending: the approve flow flips state and writes the grant in one
	// transaction, so a pending request proves no permission was conferred.
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+reqID, memberToken, nil)
	var dto ports.PermissionRequestDto
	if err := json.Unmarshal(r.Body, &dto); err != nil || r.Status != http.StatusOK || dto.State != "pending" || dto.RequesterMembershipID != memberID {
		t.Fatalf("request must stay pending: %d %s", r.Status, r.Body)
	}
}

// I1: a marketplace purchase debits the caller's own tenant wallet; under an
// operator scope it would debit the operator's tenant while naming B, so the
// route rejects the scope outright.
func TestHTTP_TenantScope_LeadPurchaseRejectsScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "scopebuy")
	op := f.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", op, struct{}{}, hosttest.ScopeHdr(b.TenantID))
	if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_supported" {
		t.Fatalf("purchase under scope: %d %s", r.Status, r.Body)
	}
}

// I2: auth/* and platform/* routes ignore the header entirely — an operator
// sending an UNKNOWN or malformed tenant id still gets a normal answer, and
// POST /tenants (a new tenant has no target tenant) does too.
func TestHTTP_TenantScope_IgnoredOnAuthAndPlatformRoutes(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	op := f.MintPlatformTokenWith(t, nil, true)
	for _, hdr := range []string{hosttest.UnknownTenantID, "not-a-uuid"} {
		for _, path := range []string{"/api/v1/auth/me/capabilities", "/api/v1/auth/sessions", "/api/v1/auth/me/activity", "/api/v1/platform/stats", "/api/v1/platform/tenants"} {
			if r := f.DoWithHeaders(t, http.MethodGet, path, op, nil, hosttest.ScopeHdr(hdr)); r.Status != http.StatusOK {
				t.Errorf("GET %s with header %q: %d %s", path, hdr, r.Status, r.Body)
			}
		}
	}
	// The same header IS validated on a tenant-plane route (control).
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, hosttest.ScopeHdr(hosttest.UnknownTenantID)); r.Status != http.StatusNotFound {
		t.Errorf("tenant-plane control: %d %s", r.Status, r.Body)
	}
	// POST /tenants with an unknown header: the registration runs (a bad body
	// is the handler's 4xx, never tenant_scope_not_found).
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants", op, ports.RegisterTenantRequest{}, hosttest.ScopeHdr(hosttest.UnknownTenantID))
	if code := hosttest.DecodeErrorCode(t, r.Body); code == "tenant_scope_not_found" || code == "invalid_tenant_scope" {
		t.Errorf("POST /tenants must ignore the header: %d %s", r.Status, r.Body)
	}
}

// I3 + M4: lifecycle / hard-delete routes conflict-check the header against
// the path tenant; scoped writes into a suspended tenant are 409 while reads
// and the lifecycle routes still work.
func TestHTTP_TenantScope_LifecycleConflictAndSuspendedTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "lifea")
	b := f.RegisterAndLogin(t, "lifeb")
	op := f.MintPlatformTokenWith(t, []string{
		permission.IdentityPermissions.Platform.TenantsManage,
	}, true)

	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/tenants/" + b.TenantID + "/suspend"},
		{http.MethodPost, "/api/v1/tenants/" + b.TenantID + "/activate"},
	} {
		r := f.DoWithHeaders(t, route.method, route.path, op, struct{}{}, hosttest.ScopeHdr(a.TenantID))
		if r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_conflict" {
			t.Errorf("%s %s with conflicting header: %d %s", route.method, route.path, r.Status, r.Body)
		}
	}

	// Suspend B (header equal to the path tenant is fine).
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants/"+b.TenantID+"/suspend", op, ports.SuspendTenantRequest{Reason: "http suspension"}, hosttest.ScopeHdr(b.TenantID)); r.Status >= 300 {
		t.Fatalf("suspend B: %d %s", r.Status, r.Body)
	}
	// Scoped read into the suspended tenant works; scoped write is 409.
	if r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", op, nil, hosttest.ScopeHdr(b.TenantID)); r.Status != http.StatusOK {
		t.Errorf("scoped read into suspended tenant: %d %s", r.Status, r.Body)
	}
	w := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", op, ports.CreateRoleRequest{Name: "Nope", HierarchyLevel: 50}, hosttest.ScopeHdr(b.TenantID))
	if w.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, w.Body) != "tenant_not_active" {
		t.Errorf("scoped write into suspended tenant: %d %s", w.Status, w.Body)
	}
	// Lifecycle route still works under scope, and writes resume afterwards.
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants/"+b.TenantID+"/activate", op, struct{}{}, hosttest.ScopeHdr(b.TenantID)); r.Status >= 300 {
		t.Fatalf("activate B under scope: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", op, ports.CreateRoleRequest{Name: "Fine", HierarchyLevel: 50}, hosttest.ScopeHdr(b.TenantID)); r.Status != http.StatusCreated {
		t.Errorf("scoped write after activation: %d %s", r.Status, r.Body)
	}
}

// I4: a scoped operator write leaves a durable trail: the outbox row carries
// act_operator_id = the operator's person id, act_reason, and tenant_id = the
// scoped tenant. A tenant user's own write (header ignored) carries none.
func TestHTTP_TenantScope_ScopedWriteCarriesOperatorAttribution(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "scopeattr")
	operatorID := ids.NewV7().String()
	op := hosttest.MintOperatorJWT(t, f, operatorID, nil, true)

	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", op, ports.CreateRoleRequest{Name: "Attributed Role", HierarchyLevel: 50}, hosttest.ScopeHdr(b.TenantID))
	if r.Status != http.StatusCreated {
		t.Fatalf("scoped create role: %d %s", r.Status, r.Body)
	}
	var scoped []messagingtest.OutboxRow
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderTenantID) == b.TenantID && row.Message.Metadata.Get(messaging.HeaderActOperatorID) != "" {
			scoped = append(scoped, row)
		}
	}
	if len(scoped) == 0 {
		t.Fatal("scoped write must leave an attributed outbox row")
	}
	for _, row := range scoped {
		if got := row.Message.Metadata.Get(messaging.HeaderActOperatorID); got != operatorID {
			t.Errorf("act_operator_id = %s, want %s", got, operatorID)
		}
		if got := row.Message.Metadata.Get(messaging.HeaderActReason); got != "tenant-via-header" {
			t.Errorf("act_reason = %s", got)
		}
	}
	scopedCount := len(scoped)

	// Control: the tenant admin's own member creation (header ignored) adds no
	// act_operator_id row.
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users", b.AccessToken, ports.CreateUserRequest{Email: "own-member@http.test", Password: "Member-Pass-2026!own", FirstName: "Own", LastName: "Member"}, hosttest.ScopeHdr(hosttest.UnknownTenantID)); r.Status != http.StatusCreated {
		t.Fatalf("own create member: %d %s", r.Status, r.Body)
	}
	attributed := 0
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderTenantID) == b.TenantID && row.Message.Metadata.Get(messaging.HeaderActOperatorID) != "" {
			attributed++
		}
	}
	if attributed != scopedCount {
		t.Errorf("a tenant user's own write must not carry act_operator_id (%d attributed rows, want %d)", attributed, scopedCount)
	}
}
