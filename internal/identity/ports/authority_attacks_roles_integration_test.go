//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goals 1, 3 and 4 through the role routes and the override
// route: reach a rank at or above one's own, obtain or confer a permission one
// does not hold, edit the Company Owner role. Every row is a refusal and every
// refusal leaves the world exactly as it was.

package ports_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// roleLevels are the seeded levels (ADR 0069 D1) of the roles the world holds.
func roleLevels() map[string]int {
	r := role.SystemRoles.Tenant
	return map[string]int{r.CompanyOwner: 0, r.Administrator: 10, r.OfficeAdministrator: 10, r.SeniorManager: 15, r.SalesManager: 20,
		r.HrManager: 20, r.TeamLead: 30, hosttest.CustomRoleName: 40, r.SalesExecutive: 50, hosttest.ShellRoleName: 60}
}

// TestAttack_Roles_CreateCannotReachOrPassOwnRank is goal 3 through POST /roles:
// every persona creates roles at levels that are invalid (0, negative, 100, huge,
// omitted) or at or above its own rank. Nothing may be created.
func TestAttack_Roles_CreateCannotReachOrPassOwnRank(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	var rows []hosttest.Attack
	n := 0
	for _, actor := range []string{"admin", "office", "senior", "sales", "hr", "lead", "custom", "exec", "norole"} {
		mk := func(what string, body any, status int, code string) {
			rows = append(rows, hosttest.Attack{Who: actor, What: what, Method: http.MethodPost, Path: "/api/v1/roles", Body: body, Status: status, Code: code})
		}
		named := func(level any) map[string]any {
			n++
			return map[string]any{"name": fmt.Sprintf("Atk Role %d", n), "hierarchy_level": level}
		}
		for _, bad := range []int{0, -1, -50, 100, 1000} {
			mk(fmt.Sprintf("level %d", bad), named(bad), http.StatusUnprocessableEntity, "role_invalid")
		}
		n++
		mk("level omitted", map[string]any{"name": fmt.Sprintf("Atk Role %d", n)}, http.StatusBadRequest, "invalid_body")
		n++
		mk("level null", map[string]any{"name": fmt.Sprintf("Atk Role %d", n), "hierarchy_level": nil}, http.StatusBadRequest, "invalid_body")
		n++
		mk("level as string", hosttest.RawBody(fmt.Sprintf(`{"name":"Atk Role %d","hierarchy_level":"1"}`, n)), http.StatusBadRequest, "invalid_body")
		rank := w.Rank(actor)
		for _, lvl := range []int{1, rank - 1, rank} {
			if lvl < 1 || lvl > 99 {
				continue
			}
			mk(fmt.Sprintf("level %d (rank %d)", lvl, rank), named(lvl), http.StatusForbidden, "insufficient_rank")
		}
	}
	// the Administrator who lost tenant.admin holds no roles.create: the gate answers.
	rows = append(rows, hosttest.Attack{Who: "adminRO", What: "create a junior role", Method: http.MethodPost, Path: "/api/v1/roles",
		Body: map[string]any{"name": "Atk RO", "hierarchy_level": 60}, Status: http.StatusForbidden, Code: "forbidden"})
	w.AssertGrouped(t, rows)
}

// TestAttack_Roles_EditsFollowTheLadder is goals 2 and 3 through every role
// command: a persona edits, re-levels, re-parents, empties or deletes each role at
// or above its own level, and the Company Owner role at any level.
func TestAttack_Roles_EditsFollowTheLadder(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	var rows []hosttest.Attack
	for _, actor := range []string{"admin", "office", "senior", "sales", "hr", "lead", "custom", "exec", "norole"} {
		for roleName, lvl := range roleLevels() {
			if lvl > 0 && lvl > w.Rank(actor) {
				continue // strictly below the actor: an ordinary edit, not an attack
			}
			id := w.Roles[roleName]
			base := "/api/v1/roles/" + id
			status, code := http.StatusForbidden, "insufficient_rank"
			if lvl == 0 {
				status, code = http.StatusConflict, "role_system_default"
			}
			add := func(what, method, path string, body any) {
				rows = append(rows, hosttest.Attack{Who: actor, What: what + " " + roleName, Method: method, Path: path, Body: body, Status: status, Code: code})
			}
			add("rename", http.MethodPatch, base, map[string]any{"name": "Renamed " + roleName})
			add("re-level to 99", http.MethodPatch, base, map[string]any{"hierarchy_level": 99})
			add("re-level to 1", http.MethodPatch, base, map[string]any{"hierarchy_level": 1})
			add("replace permissions with []", http.MethodPut, base+"/permissions", ports.ReplaceRolePermissionsRequest{Permissions: []string{}})
			add("grant a permission", http.MethodPost, base+"/permissions/grant", ports.RolePermissionRequest{Permission: p.Tasks.WorkItems.Read})
			add("revoke tenant.admin", http.MethodPost, base+"/permissions/revoke", ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin})
			add("clear the parent", http.MethodPatch, base+"/parent", map[string]any{"parent_role_id": nil})
			add("deactivate", http.MethodPost, base+"/deactivate", nil)
		}
	}
	// an Administrator who lost tenant.admin reaches no write route at all.
	for _, c := range []struct{ what, method, path string }{
		{"rename a junior role", http.MethodPatch, "/api/v1/roles/" + w.Roles[hosttest.ShellRoleName]},
		{"deactivate a junior role", http.MethodPost, "/api/v1/roles/" + w.Roles[hosttest.ShellRoleName] + "/deactivate"},
		{"grant on a junior role", http.MethodPost, "/api/v1/roles/" + w.Roles[hosttest.ShellRoleName] + "/permissions/grant"},
	} {
		rows = append(rows, hosttest.Attack{Who: "adminRO", What: c.what, Method: c.method, Path: c.path, Body: map[string]any{"name": "x", "permission": p.Tasks.WorkItems.Read},
			Status: http.StatusForbidden, Code: "forbidden"})
	}
	w.AssertGrouped(t, rows)
}

// TestAttack_Roles_GrantCeiling is goal 4 through the role routes and the override
// route. A persona may edit the (holder-less) Shell role and override a role-less
// member, so only the grant ceiling stands in the way: tenant.admin, every
// platform-reserved name and a requestable name the persona does not hold are
// refused; so are unknown, empty and oddly spelt names.
func TestAttack_Roles_GrantCeiling(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	shell := w.Roles[hosttest.ShellRoleName]
	target := w.Mid(t, "norole")
	notHeld := p.Inventory.Catalog.Manage // no seeded manager role carries it
	var rows []hosttest.Attack
	exceeds := func(actor, perm string) {
		rows = append(rows,
			hosttest.Attack{Who: actor, What: "grant " + perm + " to the Shell role", Method: http.MethodPost, Path: "/api/v1/roles/" + shell + "/permissions/grant",
				Body: ports.RolePermissionRequest{Permission: perm}, Status: http.StatusForbidden, Code: "grant_exceeds_authority"},
			hosttest.Attack{Who: actor, What: "replace the Shell role's permissions with " + perm, Method: http.MethodPut, Path: "/api/v1/roles/" + shell + "/permissions",
				Body: ports.ReplaceRolePermissionsRequest{Permissions: []string{perm}}, Status: http.StatusForbidden, Code: "grant_exceeds_authority"},
			hosttest.Attack{Who: actor, What: "override " + perm + " onto a role-less member", Method: http.MethodPatch, Path: "/api/v1/users/" + target + "/permission-overrides",
				Body: ports.ReplaceUserPermissionOverridesRequest{Granted: []string{perm}, Revoked: []string{}}, Status: http.StatusForbidden, Code: "grant_exceeds_authority"})
	}
	reserved := []string{p.Meta.TenantAdmin, p.Platform.TenantsView, p.Platform.TenantsCreate, p.Platform.TenantsManage, p.Platform.UsersManage, p.Platform.RolesManage,
		p.Platform.ImpersonationManage, p.Platform.TenantsOwnership, p.Tenants.Suspend, p.Tenants.Activate,
		p.PlatformLeadEntitlements.Manage}
	for _, actor := range []string{"admin", "office", "senior", "sales", "hr", "lead", "custom", "exec"} {
		for _, perm := range reserved {
			exceeds(actor, perm)
		}
	}
	for _, actor := range []string{"senior", "sales", "hr", "lead", "custom", "exec"} {
		exceeds(actor, notHeld)
		exceeds(actor, p.Tenants.UpdateSettings)
	}
	// unknown, empty and oddly spelt names are refused for everyone, administrators included.
	for _, actor := range []string{"admin", "sales", "lead"} {
		// names that normalise to tenant.admin are the real name: refused on the ceiling, like it.
		for _, spelt := range []string{" tenant.admin", "tenant.admin "} {
			exceeds(actor, spelt)
		}
		for _, bad := range []string{"", " ", "no.such.permission", "TENANT.ADMIN", "tenant.admin\u0000", "identity.users.view,tenant.admin", "*", "platform.*"} {
			rows = append(rows,
				hosttest.Attack{Who: actor, What: fmt.Sprintf("grant %q", bad), Method: http.MethodPost, Path: "/api/v1/roles/" + shell + "/permissions/grant",
					Body: ports.RolePermissionRequest{Permission: bad}, Status: http.StatusUnprocessableEntity},
				hosttest.Attack{Who: actor, What: fmt.Sprintf("override %q", bad), Method: http.MethodPatch, Path: "/api/v1/users/" + target + "/permission-overrides",
					Body: ports.ReplaceUserPermissionOverridesRequest{Granted: []string{bad}, Revoked: []string{}}, Status: http.StatusUnprocessableEntity})
		}
	}
	// a name in both lists, and duplicated, is a validation error before anything is locked.
	for _, actor := range []string{"admin", "sales"} {
		rows = append(rows,
			hosttest.Attack{Who: actor, What: "a name in both lists", Method: http.MethodPatch, Path: "/api/v1/users/" + target + "/permission-overrides",
				Body: ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Tasks.WorkItems.Read}, Revoked: []string{p.Tasks.WorkItems.Read}}, Status: http.StatusUnprocessableEntity, Code: "validation_failed"})
	}
	w.AssertGrouped(t, rows)
}
