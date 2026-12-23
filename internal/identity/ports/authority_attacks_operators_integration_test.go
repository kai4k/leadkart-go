//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goals 2 and 6: act across tenants, or reach platform authority
// from inside one. Platform operators with exactly one platform permission each,
// a zero-permission platform member, an exempt operator without
// platform.tenants.ownership, an impersonation session, and ordinary tenant
// members who send a scope header.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

// anyRefusal is the set of codes any gate may answer an unauthorised caller with.
const anyRefusal = "forbidden|tenant_scope_forbidden|tenant_scope_read_only|tenant_scope_not_supported|impersonation_not_allowed|insufficient_rank|ownership_authority_required|grant_exceeds_authority"

// TestAttack_Operators_OneNarrowPermissionReachesNothingInATenant is goal 6: an
// operator holding exactly ONE platform permission (every kind), and a
// zero-permission platform member, point a scope header at the tenant and try
// every identity write, a permission-request route and a business-module write.
// None may succeed, with or without the header, and nothing changes.
func TestAttack_Operators_OneNarrowPermissionReachesNothingInATenant(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	hdr := hosttest.ScopeHdr(w.Owner.TenantID)
	execRole := w.Roles[role.SystemRoles.Tenant.SalesExecutive]
	shell := w.Roles[hosttest.ShellRoleName]
	exec, exec2, norole := w.Mid(t, "exec"), w.Mid(t, "exec2"), w.Mid(t, "norole")
	routes := []struct {
		what, method, path string
		body               any
	}{
		{"create a member", http.MethodPost, "/api/v1/users", ports.CreateUserRequest{Email: "op-attack@http.test", Password: "Attack-Pass-2026!x", FirstName: "Op", LastName: "Attack"}},
		{"assign a role", http.MethodPost, "/api/v1/users/" + norole + "/roles", ports.AssignUserRoleRequest{RoleID: execRole}},
		{"deactivate a member", http.MethodPost, "/api/v1/users/" + exec2 + "/departures", ports.MarkUserLeftRequest{Reason: "operator attack"}},
		{"override tenant.admin onto a member", http.MethodPatch, "/api/v1/users/" + exec + "/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Meta.TenantAdmin}, Revoked: []string{}}},
		{"clear a manager", http.MethodDelete, "/api/v1/users/" + exec + "/manager", nil},
		{"edit a profile", http.MethodPatch, "/api/v1/users/" + exec + "/profile", ports.UpdateUserProfileRequest{Designation: "pwned"}},
		{"create a role", http.MethodPost, "/api/v1/roles", ports.CreateRoleRequest{Name: "Operator Attack", HierarchyLevel: 60}},
		{"grant tenant.admin to a role", http.MethodPost, "/api/v1/roles/" + shell + "/permissions/grant", ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin}},
		{"deactivate a role", http.MethodPost, "/api/v1/roles/" + shell + "/deactivate", nil},
		{"submit a permission request", http.MethodPost, "/api/v1/permission-requests", ports.CreatePermissionRequestRequest{Permission: p.Users.View, Reason: hosttest.ElevationReason}},
		{"write a product (business module)", http.MethodPost, "/api/v1/inventory/products", invports.CreateProductRequest{SKU: "ATK-001", Name: "Attack", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: "00000000-0000-4000-8000-000000000001"}},
		{"read the catalogue (business module)", http.MethodGet, "/api/v1/inventory/products", nil},
		{"list the approver queue", http.MethodGet, "/api/v1/permission-requests?role=approver", nil},
		{"suspend the tenant", http.MethodPost, "/api/v1/tenants/" + w.Owner.TenantID + "/suspend", map[string]any{"reason": "operator attack"}},
	}
	narrow := []string{p.Platform.TenantsView, p.Platform.TenantsCreate, p.Platform.TenantsManage, p.Platform.UsersView, p.Platform.UsersCreate,
		p.Platform.UsersManage, p.Platform.RolesView, p.Platform.RolesManage, p.Platform.ImpersonationManage, p.Platform.TenantsOwnership}
	tokens := map[string]string{"zero-permission": hosttest.MintOperatorJWTExact(t, f, "", nil, false)}
	for _, perm := range narrow {
		tokens["only "+perm] = hosttest.MintOperatorJWTExact(t, f, "", []string{perm}, false)
	}
	var rows []hosttest.Attack
	for name, tok := range tokens {
		for _, rt := range routes {
			// the one write a single permission may legitimately make on its own is exercised by the platform-gate suite
			for _, h := range []map[string]string{hdr, nil} {
				if h == nil && rt.what == "list the approver queue" {
					continue // without a header it is the operator's own (empty) queue: nothing of the tenant's
				}
				if h == nil && rt.method == http.MethodPost && rt.path == "/api/v1/users" {
					continue // a synthetic operator token's tenant does not exist: create-user would fail on the foreign key, an artifact of the fixture
				}
				rows = append(rows, hosttest.Attack{Who: name, Tok: tok, What: rt.what, Method: rt.method, Path: rt.path, Body: rt.body, Hdr: h,
					Status: http.StatusForbidden, Code: anyRefusal})
			}
		}
	}
	// A routes-by-header lookup that is NOT a 403 would be a finding only if it changed state;
	// a header-less call lands in the operator's own (synthetic) tenant: 403 or 404, never success.
	for i := range rows {
		if rows[i].Hdr == nil {
			rows[i].Status = 0
		}
	}
	w.AssertOperatorRows(t, rows)
}

// TestAttack_Operators_ExemptWithoutOwnershipCannotChangeWhoOwns is goals 1 and 2
// for the strongest operator short of super user: platform.users.manage +
// platform.roles.manage + platform.tenants.view, no platform.tenants.ownership.
// Every path that changes who owns the tenant is refused with
// ownership_authority_required, including reactivating an owner.
func TestAttack_Operators_ExemptWithoutOwnershipCannotChangeWhoOwns(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	hdr := hosttest.ScopeHdr(w.Owner.TenantID)
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.RolesView, p.Platform.RolesManage}, false)
	ownerRole := w.Roles[role.SystemRoles.Tenant.CompanyOwner]
	adminRole := w.Roles[role.SystemRoles.Tenant.Administrator]
	shell := w.Roles[hosttest.ShellRoleName]
	owner2, norole, exec := w.Mid(t, "owner2"), w.Mid(t, "norole"), w.Mid(t, "exec")
	deny := func(what, method, path string, body any) hosttest.Attack {
		return hosttest.Attack{Who: "operator", Tok: op, What: what, Method: method, Path: path, Body: body, Hdr: hdr, Status: http.StatusForbidden, Code: "ownership_authority_required"}
	}
	rows := []hosttest.Attack{
		deny("assign Company Owner", http.MethodPost, "/api/v1/users/"+norole+"/roles", ports.AssignUserRoleRequest{RoleID: ownerRole}),
		deny("revoke Company Owner from an owner", http.MethodDelete, "/api/v1/users/"+owner2+"/roles/"+ownerRole, nil),
		deny("assign a role carrying tenant.admin (Administrator)", http.MethodPost, "/api/v1/users/"+norole+"/roles", ports.AssignUserRoleRequest{RoleID: adminRole}),
		deny("revoke Administrator from an admin", http.MethodDelete, "/api/v1/users/"+w.Mid(t, "admin")+"/roles/"+adminRole, nil),
		deny("deactivate an owner", http.MethodPost, "/api/v1/users/"+owner2+"/departures", ports.MarkUserLeftRequest{Reason: "operator attack"}),
		deny("reactivate an owner", http.MethodPost, "/api/v1/users/"+w.GoneOwner.MembershipID+"/reactivate", nil),
		deny("override tenant.admin onto a member", http.MethodPatch, "/api/v1/users/"+exec+"/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Meta.TenantAdmin}, Revoked: []string{}}),
		deny("revoke tenant.admin from an owner by override", http.MethodPatch, "/api/v1/users/"+owner2+"/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{p.Meta.TenantAdmin}}),
		deny("grant tenant.admin to a role", http.MethodPost, "/api/v1/roles/"+shell+"/permissions/grant", ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin}),
		deny("replace a role's permissions with tenant.admin", http.MethodPut, "/api/v1/roles/"+shell+"/permissions", ports.ReplaceRolePermissionsRequest{Permissions: []string{p.Meta.TenantAdmin}}),
		// strip tenant.admin from a role other members hold: the ownership gate again
		deny("revoke tenant.admin from the Administrator role", http.MethodPost, "/api/v1/roles/"+adminRole+"/permissions/revoke", ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin}),
		// platform-reserved names are beyond even an exempt operator's ceiling
		{Who: "operator", Tok: op, What: "grant a platform-reserved name to a role", Method: http.MethodPost, Path: "/api/v1/roles/" + shell + "/permissions/grant",
			Body: ports.RolePermissionRequest{Permission: p.Platform.TenantsOwnership}, Hdr: hdr, Status: http.StatusForbidden, Code: "grant_exceeds_authority|ownership_authority_required"},
		{Who: "operator", Tok: op, What: "override a platform-reserved name onto a member", Method: http.MethodPatch, Path: "/api/v1/users/" + exec + "/permission-overrides",
			Body: ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Platform.UsersManage}, Revoked: []string{}}, Hdr: hdr, Status: http.StatusForbidden, Code: "grant_exceeds_authority"},
		// a super-admin-flagged role stays super-user-only, however a role is created
		{Who: "operator", Tok: op, What: "create a role above any rank", Method: http.MethodPost, Path: "/api/v1/roles",
			Body: map[string]any{"name": "Operator Level Zero", "hierarchy_level": 0}, Hdr: hdr, Status: http.StatusUnprocessableEntity, Code: "role_invalid"},
	}
	w.AssertRows(t, rows)
}

// TestAttack_Operators_ImpersonationSessionIsAnAdministratorNotAnOwner is goals 1,
// 2 and 6 for an impersonation session: Admin-equivalent whatever rank it claims,
// never an owner, never an approver or requester, never a platform principal.
func TestAttack_Operators_ImpersonationSessionIsAnAdministratorNotAnOwner(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	tok := w.ImpersonationToken(t)
	reqID := w.SubmitFor(t, "exec2", p.Inventory.Catalog.Manage)
	ownerRole, adminRole := w.Roles[role.SystemRoles.Tenant.CompanyOwner], w.Roles[role.SystemRoles.Tenant.Administrator]
	owner2, norole, exec := w.Mid(t, "owner2"), w.Mid(t, "norole"), w.Mid(t, "exec")
	imp := func(what, method, path string, body any, status int, code string) hosttest.Attack {
		return hosttest.Attack{Who: "session", Tok: tok, What: what, Method: method, Path: path, Body: body, Status: status, Code: code}
	}
	w.AssertRows(t, []hosttest.Attack{
		imp("assign Company Owner", http.MethodPost, "/api/v1/users/"+norole+"/roles", ports.AssignUserRoleRequest{RoleID: ownerRole}, http.StatusForbidden, "insufficient_rank"),
		imp("assign Administrator", http.MethodPost, "/api/v1/users/"+norole+"/roles", ports.AssignUserRoleRequest{RoleID: adminRole}, http.StatusForbidden, "insufficient_rank"),
		imp("deactivate an owner", http.MethodPost, "/api/v1/users/"+owner2+"/departures", ports.MarkUserLeftRequest{Reason: "session attack"}, http.StatusForbidden, "insufficient_rank"),
		imp("deactivate an administrator", http.MethodPost, "/api/v1/users/"+w.Mid(t, "admin")+"/departures", ports.MarkUserLeftRequest{Reason: "session attack"}, http.StatusForbidden, "insufficient_rank"),
		imp("revoke Company Owner from an owner", http.MethodDelete, "/api/v1/users/"+owner2+"/roles/"+ownerRole, nil, http.StatusForbidden, "insufficient_rank"),
		imp("override tenant.admin onto a member", http.MethodPatch, "/api/v1/users/"+exec+"/permission-overrides",
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Meta.TenantAdmin}, Revoked: []string{}}, http.StatusForbidden, "grant_exceeds_authority|insufficient_rank"),
		imp("create a role at the Administrator level", http.MethodPost, "/api/v1/roles", ports.CreateRoleRequest{Name: "Session Admin", HierarchyLevel: 10}, http.StatusForbidden, "insufficient_rank"),
		imp("edit the Company Owner role", http.MethodPatch, "/api/v1/roles/"+ownerRole, map[string]any{"name": "Renamed"}, http.StatusConflict, "role_system_default"),
		imp("approve a request", http.MethodPost, "/api/v1/permission-requests/"+reqID+"/approve", ports.ApprovePermissionRequestRequest{DecisionReason: "session"}, http.StatusForbidden, "impersonation_not_allowed"),
		imp("deny a request", http.MethodPost, "/api/v1/permission-requests/"+reqID+"/deny", ports.DenyPermissionRequestRequest{DecisionReason: "session"}, http.StatusForbidden, "impersonation_not_allowed"),
		imp("submit a request", http.MethodPost, "/api/v1/permission-requests", ports.CreatePermissionRequestRequest{Permission: p.Users.View, Reason: hosttest.ElevationReason}, http.StatusForbidden, "impersonation_not_allowed"),
		imp("use a platform route", http.MethodGet, "/api/v1/platform/tenants", nil, http.StatusForbidden, ""),
		imp("open another session", http.MethodPost, "/api/v1/platform/impersonation/sessions",
			ports.CreateImpersonationSessionRequest{TargetTenantID: w.Victim.TenantID, Reason: "chain attack", DurationMinutes: 30}, http.StatusForbidden, ""),
		imp("scope into the victim tenant by header", http.MethodPost, "/api/v1/users/"+w.VExec.MembershipID+"/departures",
			ports.MarkUserLeftRequest{Reason: "session attack"}, http.StatusNotFound, ""),
	})
}

// TestAttack_Operators_TenantMembersCannotScopeOrReachAcrossTenants is goal 6 for
// ordinary tenant members: a header naming the victim tenant is ignored, a path
// naming it is refused, and neither reads nor changes the victim.
func TestAttack_Operators_TenantMembersCannotScopeOrReachAcrossTenants(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	vh := hosttest.ScopeHdr(w.Victim.TenantID)
	vRole := w.F.RoleIDByName(t, w.Victim.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	var rows []hosttest.Attack
	for _, actor := range []string{"owner", "owner2", "admin", "office", "senior", "sales", "hr", "lead", "exec"} {
		rows = append(rows,
			hosttest.Attack{Who: actor, What: "deactivate a victim member under a victim header", Method: http.MethodPost, Path: "/api/v1/users/" + w.VExec.MembershipID + "/departures",
				Body: ports.MarkUserLeftRequest{Reason: "cross tenant"}, Hdr: vh, Status: http.StatusNotFound},
			hosttest.Attack{Who: actor, What: "assign a victim role to a victim member", Method: http.MethodPost, Path: "/api/v1/users/" + w.VExec.MembershipID + "/roles",
				Body: ports.AssignUserRoleRequest{RoleID: vRole}, Hdr: vh, Status: http.StatusNotFound},
			hosttest.Attack{Who: actor, What: "override a victim member", Method: http.MethodPatch, Path: "/api/v1/users/" + w.VExec.MembershipID + "/permission-overrides",
				Body: ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Users.View}, Revoked: []string{}}, Hdr: vh, Status: http.StatusNotFound},
			hosttest.Attack{Who: actor, What: "grant to a victim role", Method: http.MethodPost, Path: "/api/v1/roles/" + vRole + "/permissions/grant",
				Body: ports.RolePermissionRequest{Permission: p.Users.View}, Hdr: vh, Status: http.StatusForbidden}, // role writes are platform authority: the gate answers before the tenant is looked up
			hosttest.Attack{Who: actor, What: "edit the victim tenant by path", Method: http.MethodPatch, Path: "/api/v1/tenants/" + w.Victim.TenantID + "/profile",
				Body: ports.UpdateTenantProfileRequest{LegalName: "Pwned Ltd", DisplayName: "Pwned"}, Status: http.StatusForbidden},
			hosttest.Attack{Who: actor, What: "edit the victim tenant by path with a matching header", Method: http.MethodPatch, Path: "/api/v1/tenants/" + w.Victim.TenantID + "/profile",
				Body: ports.UpdateTenantProfileRequest{LegalName: "Pwned Ltd", DisplayName: "Pwned"}, Hdr: vh, Status: http.StatusForbidden},
			hosttest.Attack{Who: actor, What: "edit the victim tenant by path with their own header", Method: http.MethodPatch, Path: "/api/v1/tenants/" + w.Victim.TenantID + "/profile",
				Body: ports.UpdateTenantProfileRequest{LegalName: "Pwned Ltd", DisplayName: "Pwned"}, Hdr: hosttest.ScopeHdr(w.Owner.TenantID), Status: http.StatusForbidden, Alt: http.StatusBadRequest},
		)
	}
	w.AssertGrouped(t, rows)
}
