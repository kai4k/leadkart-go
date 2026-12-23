//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite: who may add users. Owner ruling 2026-11-21: "SuperAdmin and
// Platform Team, Company Admin and Company Owner are allowed to add users only."
// Every persona below the Administrator tier is refused on every route that adds
// a member and on every way of obtaining the permission, even though the world
// holds the permission as STALE DATA (an override on every persona below the tier
// and in the custom role), the way an existing tenant does from before the
// ruling; the Owner, the Administrators and the operators succeed.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// atkAtTheTier are the personas at the tier that add users: the second owner,
// the Administrator and the Office Administrator (level 10, the admin tier).
var atkAtTheTier = []string{"owner2", "admin", "office"}

func addUserBody(tag string) ports.CreateUserRequest {
	id := ids.NewV7().String()
	return ports.CreateUserRequest{Email: tag + "-" + id[len(id)-8:] + "@http.test", Password: "Added-Pass-2026!" + id[len(id)-6:], FirstName: tag, LastName: "Added"}
}

// TestAttack_AddUsers_NobodyBelowTheAdministratorTierAddsAUser: POST /users for
// every persona below the tier, each holding the permission as stale data, is 403
// and writes nothing; the personas at the tier succeed.
func TestAttack_AddUsers_NobodyBelowTheAdministratorTierAddsAUser(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	var rows []hosttest.Attack
	for _, who := range hosttest.AtkBelowTheTier {
		rows = append(rows, hosttest.Attack{Who: who, What: "POST /users", Method: http.MethodPost, Path: "/api/v1/users", Body: addUserBody(who), Status: http.StatusForbidden, Code: "forbidden"})
	}
	// the Administrator whose tenant.admin was removed (an existing tenant's) holds no create either
	rows = append(rows, hosttest.Attack{Who: "adminRO", What: "POST /users", Method: http.MethodPost, Path: "/api/v1/users", Body: addUserBody("adminro"), Status: http.StatusForbidden, Code: "forbidden"})
	w.AssertGrouped(t, rows)
	for _, who := range atkAtTheTier {
		if r := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/users", w.Tok(t, who), addUserBody(who)); r.Status != http.StatusCreated {
			t.Errorf("%s adds a user: %d %s, want 201", who, r.Status, r.Body)
		}
	}
	if r := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/users", w.Owner.AccessToken, addUserBody("owner")); r.Status != http.StatusCreated {
		t.Errorf("the owner adds a user: %d %s, want 201", r.Status, r.Body)
	}
}

// capabilities: the stale grant does not reach effective_permissions, so the
// front-end hides "Add member" for everyone below the tier and shows it at it.
func TestAttack_AddUsers_CapabilitiesDoNotListItBelowTheTier(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	create := permission.IdentityPermissions.Users.Create
	has := func(who string) bool {
		r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", w.Tok(t, who), nil)
		var c ports.CapabilitiesDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("capabilities of %s: %d %s", who, r.Status, r.Body)
		}
		return slices.Contains(c.EffectivePermissions, create)
	}
	for _, who := range hosttest.AtkBelowTheTier {
		if has(who) {
			t.Errorf("%s: effective_permissions lists identity.users.create", who)
		}
	}
	for _, who := range append([]string{"owner"}, atkAtTheTier...) {
		if !has(who) {
			t.Errorf("%s: effective_permissions does not list identity.users.create", who)
		}
	}
}

// TestAttack_AddUsers_NoWayToObtainItBelowTheTier: by role edit, by override, by
// request and by approval, nothing changes.
func TestAttack_AddUsers_NoWayToObtainItBelowTheTier(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	create := permission.IdentityPermissions.Users.Create
	const refused = "admin_tier_required"
	shell, custom := w.Roles[hosttest.ShellRoleName], w.Roles[hosttest.CustomRoleName]
	var rows []hosttest.Attack
	// role edits, by a platform actor (an impersonation session: role writes are LeadKart authority, the
	// company owner is stopped by the gate): a role below the tier cannot contain it
	session := w.ImpersonationToken(t)
	rows = append(rows,
		hosttest.Attack{Tok: session, Who: "session", What: "grant it to an executive-level role", Method: http.MethodPost, Path: "/api/v1/roles/" + shell + "/permissions/grant", Body: ports.RolePermissionRequest{Permission: create}, Status: http.StatusForbidden, Code: refused},
		hosttest.Attack{Tok: session, Who: "session", What: "replace an executive-level role's set with it", Method: http.MethodPut, Path: "/api/v1/roles/" + shell + "/permissions", Body: ports.ReplaceRolePermissionsRequest{Permissions: []string{create}}, Status: http.StatusForbidden, Code: refused},
		hosttest.Attack{Tok: session, Who: "session", What: "grant it to the custom level-40 role", Method: http.MethodPost, Path: "/api/v1/roles/" + custom + "/permissions/grant", Body: ports.RolePermissionRequest{Permission: create}, Status: http.StatusForbidden, Code: refused},
		hosttest.Attack{Who: "owner", What: "assign the stale custom role (it holds it) to a member", Method: http.MethodPost, Path: "/api/v1/users/" + w.Mid(t, "norole") + "/roles", Body: ports.AssignUserRoleRequest{RoleID: custom}, Status: http.StatusForbidden, Code: refused},
	)
	// overrides, by the owner and by the Administrator, onto every persona below the tier
	for _, who := range hosttest.AtkBelowTheTier {
		for _, by := range []string{"owner", "admin"} {
			rows = append(rows, hosttest.Attack{Who: by, What: "override it onto " + who, Method: http.MethodPatch, Path: "/api/v1/users/" + w.Mid(t, who) + "/permission-overrides",
				Body: ports.ReplaceUserPermissionOverridesRequest{Granted: []string{create}, Revoked: []string{}}, Status: http.StatusForbidden, Code: refused})
		}
	}
	// requests, by every persona below the tier that may ask for anything at all
	for _, who := range []string{"senior", "sales", "hr", "lead", "exec", "exec2"} {
		rows = append(rows, hosttest.Attack{Who: who, What: "request it", Method: http.MethodPost, Path: "/api/v1/permission-requests",
			Body: ports.CreatePermissionRequestRequest{Permission: create, Reason: hosttest.ElevationReason}, Status: http.StatusForbidden, Code: refused})
	}
	// approvals of stored requests, by the Administrator and the owner
	for _, who := range []string{"exec", "lead", "sales"} {
		id := w.PlantStalePendingRequest(t, who)
		for _, by := range []string{"admin", "owner"} {
			rows = append(rows, hosttest.Attack{Who: by, What: "approve it for " + who, Method: http.MethodPost, Path: "/api/v1/permission-requests/" + id + "/approve",
				Body: ports.ApprovePermissionRequestRequest{DecisionReason: "ok"}, Status: http.StatusForbidden, Code: refused})
		}
	}
	w.AssertRows(t, rows)
}

// The platform side keeps adding users: a super user, an operator holding
// platform.users.create or platform.users.manage (through the tenant-scope
// header) and an impersonation session succeed; an operator holding neither
// does not.
func TestAttack_AddUsers_TheOperatorsStillAddUsers(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	hdr := hosttest.ScopeHdr(w.Owner.TenantID)
	mint := func(super bool, perms ...string) string {
		// platform.tenants.view is what lets an operator select a foreign tenant at all
		return hosttest.MintOperatorJWTExact(t, f, "", append([]string{p.Platform.TenantsView}, perms...), super)
	}
	for _, tc := range []struct {
		name string
		tok  string
		want int
	}{
		{"super user", mint(true), http.StatusCreated},
		{"operator with platform.users.create", mint(false, p.Platform.UsersCreate), http.StatusCreated},
		{"operator with platform.users.manage", mint(false, p.Platform.UsersManage), http.StatusCreated},
		{"operator with platform.users.view only", mint(false, p.Platform.UsersView), http.StatusForbidden},
		{"operator with tenants.manage only", mint(false, p.Platform.TenantsManage), http.StatusForbidden},
	} {
		r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users", tc.tok, addUserBody("op"), hdr)
		if r.Status != tc.want {
			t.Errorf("%s adds a user through the scope header: %d %s, want %d", tc.name, r.Status, r.Body, tc.want)
		}
	}
	_, sess := f.OpenImpersonation(t, w.Owner.TenantID)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", sess.AccessToken, addUserBody("session")); r.Status != http.StatusCreated {
		t.Errorf("an impersonation session adds a user: %d %s, want 201", r.Status, r.Body)
	}
	// the operator path never lifts the rule on the permission itself: the operator
	// cannot hand it to a member below the tier either
	op := mint(false, p.Platform.UsersManage, p.Platform.RolesManage)
	r := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/users/"+w.Mid(t, "exec")+"/permission-overrides", op,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Users.Create}, Revoked: []string{}}, hdr)
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != "admin_tier_required" {
		t.Errorf("an operator overrides it onto an executive: %d %s, want 403 admin_tier_required", r.Status, r.Body)
	}
}
