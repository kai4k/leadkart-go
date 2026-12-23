//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0069 R3 (amended in hierarchy round 4): what a platform operator may and
// may not do inside a customer tenant under X-Tenant-Id. The exemption covers
// day-to-day repair (rank-free, ceiling = everything tenant.admin implies); who
// OWNS the tenant needs platform.tenants.ownership; and the owner guards, the
// super-admin rule and the platform tenant's own rank rules still bind.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const ownershipRequired = "ownership_authority_required"

func TestHTTP_OperatorExemption_OwnershipNeedsItsOwnPermission(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	p := permission.IdentityPermissions
	b := f.RegisterAndLogin(t, "ownership")
	roleID := func(name string) string { return f.RoleIDByName(t, b.AccessToken, name) }
	second := f.AddSecondOwner(t, b, "second-owner")
	exec := f.CreateMember(t, b, "exec")
	hdr := hosttest.ScopeHdr(b.TenantID)

	usersOnly := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage}, false)
	rolesOnly := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.RolesView, p.Platform.RolesManage}, false)
	withOwnership := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.RolesView, p.Platform.RolesManage, p.Platform.TenantsOwnership}, false)

	user := func(m hosttest.CreatedMember, suffix string) string {
		return "/api/v1/users/" + m.MembershipID + suffix
	}
	assign := func(tok string, m hosttest.CreatedMember, roleName string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, user(m, "/roles"), tok, ports.AssignUserRoleRequest{RoleID: roleID(roleName)}, hdr)
	}
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("assigning Company Owner", func(t *testing.T) {
		f.WantForbidden(t, "roles.manage only", assign(rolesOnly, exec, role.SystemRoles.Tenant.CompanyOwner), http.StatusForbidden, ownershipRequired)
		if r := assign(withOwnership, exec, role.SystemRoles.Tenant.CompanyOwner); r.Status != http.StatusOK {
			t.Fatalf("with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
		// Revoking it is the same decision.
		f.WantForbidden(t, "revoking Company Owner with roles.manage only",
			f.DoWithHeaders(t, http.MethodDelete, user(exec, "/roles/"+roleID(role.SystemRoles.Tenant.CompanyOwner)), rolesOnly, nil, hdr),
			http.StatusForbidden, ownershipRequired)
		if r := f.DoWithHeaders(t, http.MethodDelete, user(exec, "/roles/"+roleID(role.SystemRoles.Tenant.CompanyOwner)), withOwnership, nil, hdr); r.Status != http.StatusOK {
			t.Fatalf("revoke with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a role that carries tenant.admin", func(t *testing.T) {
		f.WantForbidden(t, "assign Administrator, roles.manage only", assign(rolesOnly, exec, role.SystemRoles.Tenant.Administrator), http.StatusForbidden, ownershipRequired)
		if r := assign(withOwnership, exec, role.SystemRoles.Tenant.Administrator); r.Status != http.StatusOK {
			t.Fatalf("assign Administrator with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
		if r := f.DoWithHeaders(t, http.MethodDelete, user(exec, "/roles/"+roleID(role.SystemRoles.Tenant.Administrator)), withOwnership, nil, hdr); r.Status != http.StatusOK {
			t.Fatalf("revoke Administrator with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("tenant.admin by override", func(t *testing.T) {
		grant := ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Meta.TenantAdmin}, Revoked: []string{}}
		f.WantForbidden(t, "users.manage only confers tenant.admin",
			f.DoWithHeaders(t, http.MethodPatch, user(exec, "/permission-overrides"), usersOnly, grant, hdr), http.StatusForbidden, ownershipRequired)
		if r := f.DoWithHeaders(t, http.MethodPatch, user(exec, "/permission-overrides"), withOwnership, grant, hdr); r.Status != http.StatusOK {
			t.Fatalf("confer tenant.admin with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
		f.WantForbidden(t, "users.manage only removes tenant.admin",
			f.DoWithHeaders(t, http.MethodPatch, user(exec, "/permission-overrides"), usersOnly,
				ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}, hdr), http.StatusForbidden, ownershipRequired)
		if r := f.DoWithHeaders(t, http.MethodPatch, user(exec, "/permission-overrides"), withOwnership,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}, hdr); r.Status != http.StatusOK {
			t.Fatalf("remove tenant.admin with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("deactivating an owner", func(t *testing.T) {
		f.WantForbidden(t, "users.manage only deactivates an owner",
			f.DoWithHeaders(t, http.MethodPost, user(second, "/departures"), usersOnly, ports.MarkUserLeftRequest{Reason: "ownership test"}, hdr),
			http.StatusForbidden, ownershipRequired)
		if r := f.DoWithHeaders(t, http.MethodPost, user(second, "/departures"), withOwnership, ports.MarkUserLeftRequest{Reason: "ownership test"}, hdr); r.Status != http.StatusOK {
			t.Fatalf("deactivate an owner with platform.tenants.ownership: %d %s, want 200", r.Status, r.Body)
		}
		// Bringing an owner back is the same ownership decision (hierarchy round 5).
		f.WantForbidden(t, "users.manage only reactivates an owner",
			f.DoWithHeaders(t, http.MethodPost, user(second, "/reactivate"), usersOnly, nil, hdr), http.StatusForbidden, ownershipRequired)
		if u := f.GetUser(t, b.AccessToken, second.MembershipID); u.Status != "left" {
			t.Errorf("the refused reactivation left the owner %q, want left", u.Status)
		}
		if r := f.DoWithHeaders(t, http.MethodPost, user(second, "/reactivate"), withOwnership, nil, hdr); r.Status != http.StatusCreated {
			t.Fatalf("reactivate an owner with platform.tenants.ownership: %d, want 201", r.Status)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("everything else the exemption allows stays allowed", func(t *testing.T) {
		// roles.assign only: the write commits, and without identity.users.view it answers no body (ADR 0074)
		if r := assign(rolesOnly, exec, role.SystemRoles.Tenant.SalesExecutive); r.Status != http.StatusNoContent {
			t.Errorf("assign a day-to-day role without ownership: %d %s, want 204", r.Status, r.Body)
		}
		if r := f.DoWithHeaders(t, http.MethodPatch, user(exec, "/permission-overrides"), usersOnly,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Crm.Leads.Read}, Revoked: []string{}}, hdr); r.Status != http.StatusOK {
			t.Errorf("change non-ownership overrides without ownership: %d %s, want 200", r.Status, r.Body)
		}
		if r := f.DoWithHeaders(t, http.MethodPost, user(exec, "/departures"), usersOnly, ports.MarkUserLeftRequest{Reason: "day-to-day repair"}, hdr); r.Status != http.StatusOK {
			t.Errorf("deactivate a non-owner without ownership: %d %s, want 200", r.Status, r.Body)
		}
		if r := f.DoWithHeaders(t, http.MethodPost, user(exec, "/reactivate"), usersOnly, nil, hdr); r.Status != http.StatusCreated {
			t.Errorf("reactivate a non-owner without ownership: %d, want 201", r.Status)
		}
	})
}

func TestHTTP_OperatorExemption_StillBoundByOwnerGuardsAndSuperAdmin(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	p := permission.IdentityPermissions
	b := f.RegisterAndLogin(t, "exempt-bounds")
	hdr := hosttest.ScopeHdr(b.TenantID)
	// Even holding platform.tenants.ownership, the exemption is not a super user.
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.RolesView, p.Platform.RolesManage, p.Platform.TenantsOwnership}, false)
	ownerRole := f.RoleIDByName(t, b.AccessToken, role.SystemRoles.Tenant.CompanyOwner)

	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("cannot remove the last owner", func(t *testing.T) {
		f.WantForbidden(t, "deactivate the sole owner",
			f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+b.MembershipID+"/departures", op, ports.MarkUserLeftRequest{Reason: "bounds test"}, hdr),
			http.StatusConflict, "last_owner_protected")
		f.WantForbidden(t, "revoke Company Owner from the sole owner",
			f.DoWithHeaders(t, http.MethodDelete, "/api/v1/users/"+b.MembershipID+"/roles/"+ownerRole, op, nil, hdr),
			http.StatusConflict, "last_owner_protected")
		if u := f.GetUser(t, b.AccessToken, b.MembershipID); u.Status != "active" {
			t.Errorf("the sole owner is %q after refused removals", u.Status)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("cannot act on a super-admin member", func(t *testing.T) {
		sa := f.AddSeededRoleMember(t, b, "super-admin", hosttest.SeededRole{Name: "Support Super", Level: 1, SuperAdmin: true})
		exec := f.RoleIDByName(t, b.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
		f.WantForbidden(t, "assign a role to a super-admin member",
			f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+sa.MembershipID+"/roles", op, ports.AssignUserRoleRequest{RoleID: exec}, hdr),
			http.StatusForbidden, "insufficient_rank")
		f.WantForbidden(t, "deactivate a super-admin member",
			f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+sa.MembershipID+"/departures", op, ports.MarkUserLeftRequest{Reason: "bounds test"}, hdr),
			http.StatusForbidden, "insufficient_rank")
	})
}

// Inside the platform tenant itself an operator is an ordinary member: rank
// decides, the exemption and the ownership gate do not apply.
func TestHTTP_OperatorExemption_InsideThePlatformTenantFollowsRank(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	plat := f.RegisterPlatformTenant(t)
	p := permission.IdentityPermissions
	op := f.CreateMember(t, plat, "plat-op")
	target := f.CreateMember(t, plat, "plat-target")
	platOwnerRole := f.RoleIDByName(t, plat.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
	mint := f.MintMemberToken
	opTok := mint(t, plat, op, p.Platform.UsersManage, p.Platform.RolesManage, p.Platform.TenantsOwnership)

	// A role-less platform member holding every operator permission still has no rank.
	f.WantForbidden(t, "operator assigns Company Owner inside the platform tenant",
		f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+target.MembershipID+"/roles", opTok, ports.AssignUserRoleRequest{RoleID: platOwnerRole}),
		http.StatusForbidden, "insufficient_rank")
	f.WantForbidden(t, "operator deactivates the platform owner",
		f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+plat.MembershipID+"/departures", opTok, ports.MarkUserLeftRequest{Reason: "rank test"}),
		http.StatusForbidden, "insufficient_rank")
	if u := f.GetUser(t, plat.AccessToken, plat.MembershipID); u.Status != "active" {
		t.Errorf("the platform owner is %q after a refused deactivation", u.Status)
	}
	if u := f.GetUser(t, plat.AccessToken, target.MembershipID); len(u.RoleIDs) != 0 {
		t.Errorf("the refused assignment gave the target roles %v", u.RoleIDs)
	}
}
