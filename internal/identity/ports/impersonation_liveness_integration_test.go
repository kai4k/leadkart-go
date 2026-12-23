//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// ADR 0069 D2 — an impersonation token is only as alive as its session: ending
// the session (or letting it expire) kills the token on EVERY route, not only on
// authority commands.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Impersonation_EndedSessionIsDeadOnEveryRoute(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "acme")
	p := permission.IdentityPermissions
	opTok := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: "liveness http session", DurationMinutes: 30})
	if sess.Status != http.StatusCreated {
		t.Fatalf("create session: %d %s", sess.Status, sess.Body)
	}
	var out ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(sess.Body, &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	routes := []struct{ name, method, path string }{
		{"identity authority route", http.MethodGet, "/api/v1/roles"},
		{"another module's route", http.MethodGet, "/api/v1/inventory/products"},
	}
	for _, r := range routes {
		if got := f.AuthedJSON(t, r.method, r.path, out.AccessToken, nil); got.Status != http.StatusOK {
			t.Fatalf("%s while the session is live: %d %s", r.name, got.Status, got.Body)
		}
	}
	// An authority write: assign a role to a member (POST /users answers 500 for a
	// session today - its synthetic membership id violates created_by's FK; reported, not part of this fix).
	member := f.CreateMember(t, tenantA, "liveness")
	salesExec := f.RoleIDByName(t, tenantA.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	if got := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/roles", out.AccessToken, ports.AssignUserRoleRequest{RoleID: salesExec}); got.Status != http.StatusOK {
		t.Fatalf("authority write while live: %d %s", got.Status, got.Body)
	}

	if end := f.AuthedJSON(t, http.MethodDelete, "/api/v1/platform/impersonation/sessions/"+out.SessionID, opTok, nil); end.Status != http.StatusNoContent {
		t.Fatalf("end session: %d %s", end.Status, end.Body)
	}
	for _, r := range routes {
		got := f.AuthedJSON(t, r.method, r.path, out.AccessToken, nil)
		if got.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(got) != "stale_token" {
			t.Errorf("%s after the session ended: %d %.80s; want 401 stale_token", r.name, got.Status, got.Body)
		}
	}
	member2 := f.CreateMember(t, tenantA, "liveness2")
	if got := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+member2.MembershipID+"/roles", out.AccessToken, ports.AssignUserRoleRequest{RoleID: salesExec}); got.Status != http.StatusUnauthorized {
		t.Errorf("authority write after the session ended: %d %s; want 401", got.Status, got.Body)
	}
	// The operator's own token is unaffected by ending the session.
	if got := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", opTok, nil); got.Status != http.StatusOK {
		t.Errorf("operator token after ending the session: %d %s", got.Status, got.Body)
	}
}
