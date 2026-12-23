//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — the cascade test crosses the real forwarder, router and
// Postgres; a virtual clock cannot order them.

// Hierarchy round 5, commit 1 (ADR 0069): editing a role is acting on everyone
// who holds it. A role's level need not match its holders' ranks, so the ROLE
// checks alone let a manager confer permissions on, or strip them from, peers
// and seniors, and let a member make a time-bound permission permanent for
// themself. Every scenario runs through the real mux.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestHTTP_RoleEdits_ReLevelCannotInvertAReportingLine: the platform operator re-levels
// a custom executive role from 50 to 16; its holders would then outrank their
// own Sales Manager.
func TestHTTP_RoleEdits_ReLevelCannotInvertAReportingLine(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "relevel")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }

	sm := f.CreateMember(t, owner, "salesmgr")
	f.AssignRole(t, owner.AccessToken, sm.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	exec := f.CreateMember(t, owner, "exec")
	custom := f.CustomRole(t, owner.AccessToken, "Exec2", 50)
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, custom)
	f.SetManager(t, owner.AccessToken, exec.MembershipID, sm.MembershipID)

	lvl := 16
	r := f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+custom, owner.AccessToken, ports.UpdateRoleRequest{HierarchyLevel: &lvl})
	f.WantForbidden(t, "re-level 50 -> 16 above the holder's manager (rank 20)", r, http.StatusUnprocessableEntity, "role_level_breaks_reporting")
	if got := f.RoleDto(t, owner.AccessToken, custom).HierarchyLevel; got != 50 {
		t.Errorf("the level changed to %d although the call was refused", got)
	}

	// A re-level that keeps every reporting line strictly ordered still works.
	ok := 30
	if r := f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+custom, owner.AccessToken, ports.UpdateRoleRequest{HierarchyLevel: &ok}); r.Status != http.StatusOK {
		t.Errorf("re-level 50 -> 30 (still junior to the manager at 20): %d %s, want 200", r.Status, r.Body)
	}
}

// TestHTTP_RoleEdits_EndHoldersStaleTokens: a permission removed from a role (or
// a re-level) rotates every active holder's stamp in the same transaction, so a
// holder's old token answers 401 stale_token on another module's route, the
// refresh succeeds, and the permission is gone.
func TestHTTP_RoleEdits_EndHoldersStaleTokens(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureWithCascade(t, time.Now)
	owner := f.RegisterAndLogin(t, "rolestamp")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	const perm = "inventory.catalog.read"

	m := f.CreateMember(t, owner, "holder")
	f.AssignRole(t, owner.AccessToken, m.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	custom := f.CustomRole(t, owner.AccessToken, "Catalogue readers", 60)
	if r := f.GrantRolePerm(t, owner.AccessToken, custom, perm); r.Status != http.StatusOK {
		t.Fatalf("grant %s to the custom role: %d %s", perm, r.Status, r.Body)
	}
	f.AssignRole(t, owner.AccessToken, m.MembershipID, custom)
	pair := f.LoginPair(t, m.Email, m.Password)
	products := func(token string) int {
		return f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products", token, nil).Status
	}
	if s := products(pair.AccessToken); s != http.StatusOK {
		t.Fatalf("sanity: the holder reads the catalogue through the role: %d", s)
	}
	f.WarmStamp(t, pair.AccessToken)

	if r := f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+custom+"/permissions/revoke", owner.AccessToken, ports.RolePermissionRequest{Permission: perm}); r.Status != http.StatusOK {
		t.Fatalf("owner revokes %s from the role: %d %s", perm, r.Status, r.Body)
	}
	if s := f.UntilStale(t, pair.AccessToken); s.Status != http.StatusUnauthorized || hosttest.DecodeError(t, s.Body).Error != "stale_token" {
		t.Fatalf("holder's old token after the role lost a permission: %d %s, want 401 stale_token", s.Status, s.Body)
	}
	rr := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken})
	if rr.Status != http.StatusOK {
		t.Fatalf("refresh: %d %s, want 200 (the session survives)", rr.Status, rr.Body)
	}
	var fresh ports.LoginResponse
	if err := json.Unmarshal(rr.Body, &fresh); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if got := products(fresh.AccessToken); got != http.StatusForbidden {
		t.Errorf("refreshed token reads the catalogue: %d, want 403", got)
	}
	if perms, _ := hosttest.TokenClaims(t, fresh.AccessToken)["permission"].([]any); slices.Contains(perms, any(perm)) {
		t.Errorf("refreshed token still carries %s", perm)
	}

	// A re-level ends the stale token too.
	f.EvictStamp(t, m.PersonID)
	pair = f.LoginPair(t, m.Email, m.Password)
	f.WarmStamp(t, pair.AccessToken)
	lvl := 55
	if r := f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+custom, owner.AccessToken, ports.UpdateRoleRequest{HierarchyLevel: &lvl}); r.Status != http.StatusOK {
		t.Fatalf("owner re-levels the role: %d %s", r.Status, r.Body)
	}
	if s := f.UntilStale(t, pair.AccessToken); s.Status != http.StatusUnauthorized {
		t.Errorf("holder's old token after a re-level: %d %s, want 401 stale_token", s.Status, s.Body)
	}

	// A rename-only edit rotates nothing.
	f.EvictStamp(t, m.PersonID)
	pair = f.LoginPair(t, m.Email, m.Password)
	f.WarmStamp(t, pair.AccessToken)
	if r := f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+custom, owner.AccessToken, ports.UpdateRoleRequest{Name: "Catalogue readers v2"}); r.Status != http.StatusOK {
		t.Fatalf("owner renames the role: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", pair.AccessToken, nil); r.Status != http.StatusOK {
		t.Errorf("a rename ended the holder's token: %d %s, want 200", r.Status, r.Body)
	}
}

// Owner ruling 2026-11-25 (ADR 0073 addendum): creating, editing and deleting a role is LeadKart platform
// authority, so a company manager never reaches the role-edit commands. The rank, ceiling and holder rules
// those scenarios exercised are decided in the authority policy (role_management_test, authority unit tests)
// and still bind the platform actor; the route gate refusal is proved in platform_role_writes_integration_test.go.
