//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0069 H2: every membership command acts only DOWNWARD the rank ladder.
// A caller whose ROUTE permission passes (here: an Administrator, or a
// Manager given identity.users.update by override) must still be refused
// when the target is not strictly more junior. One scenario per command,
// through the real mux.

package ports_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestHTTP_MembershipCommands_ActOnlyDownTheLadder: each command is refused
// with insufficient_rank when the actor does not outrank the target, and the
// refused call changes nothing.
func TestHTTP_MembershipCommands_ActOnlyDownTheLadder(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "ladder")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	ownerRole := roleID(role.SystemRoles.Tenant.CompanyOwner)
	p := permission.IdentityPermissions

	owner2 := f.CreateMember(t, owner, "owner2")
	f.AssignRole(t, owner.AccessToken, owner2.MembershipID, ownerRole)
	adminM := f.CreateMember(t, owner, "admin")
	f.AssignRole(t, owner.AccessToken, adminM.MembershipID, roleID(role.SystemRoles.Tenant.Administrator))
	mgr1 := f.CreateMember(t, owner, "mgr1")
	f.AssignRole(t, owner.AccessToken, mgr1.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	// mgr1 passes the manager-route permission only through an override.
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+mgr1.MembershipID+"/permission-overrides", owner.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Users.Update, p.Users.UpdatePermissions}, Revoked: []string{}}); r.Status != http.StatusOK {
		t.Fatalf("grant users.update override: %d %s", r.Status, r.Body)
	}
	mgr2 := f.CreateMember(t, owner, "mgr2")
	f.AssignRole(t, owner.AccessToken, mgr2.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+exec.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: mgr2.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("link exec -> mgr2: %d %s", r.Status, r.Body)
	}
	newcomer := f.CreateMember(t, owner, "newcomer")
	adminTok := f.LoginToken(t, adminM.Email, adminM.Password)
	mgr1Tok := f.LoginToken(t, mgr1.Email, mgr1.Password)

	const insufficient = "insufficient_rank"
	userPath := func(m hosttest.CreatedMember, suffix string) string {
		return "/api/v1/users/" + m.MembershipID + suffix
	}

	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("assign: an Administrator cannot assign Company Owner", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPost, userPath(newcomer, "/roles"), adminTok, ports.AssignUserRoleRequest{RoleID: ownerRole})
		f.WantForbidden(t, "admin assigns Company Owner", r, http.StatusForbidden, insufficient)
		if u := f.GetUser(t, owner.AccessToken, newcomer.MembershipID); slices.Contains(u.RoleIDs, ownerRole) {
			t.Errorf("newcomer holds Company Owner after a refused assign: %v", u.RoleIDs)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("revoke: an Administrator cannot strip an owner's Company Owner role", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodDelete, userPath(owner2, "/roles/"+ownerRole), adminTok, nil)
		f.WantForbidden(t, "admin revokes Company Owner", r, http.StatusForbidden, insufficient)
		if u := f.GetUser(t, owner.AccessToken, owner2.MembershipID); !slices.Contains(u.RoleIDs, ownerRole) {
			t.Errorf("owner2 lost Company Owner despite the refusal: %v", u.RoleIDs)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("overrides: an Administrator cannot change an owner's overrides", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPatch, userPath(owner2, "/permission-overrides"), adminTok,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{p.Crm.Leads.Read}})
		f.WantForbidden(t, "admin revokes an owner's permission", r, http.StatusForbidden, insufficient)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("deactivate: an Administrator cannot deactivate an owner", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPost, userPath(owner2, "/departures"), adminTok,
			ports.MarkUserLeftRequest{Reason: "rank test"})
		f.WantForbidden(t, "admin deactivates an owner", r, http.StatusForbidden, insufficient)
		if u := f.GetUser(t, owner.AccessToken, owner2.MembershipID); u.Status != "active" {
			t.Errorf("owner2 status = %q after a refused deactivate, want active", u.Status)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	// A reactivation issues the sign-in like a reset (RR2-C1): an owner's is LeadKart staff's alone.
	t.Run("reactivate: only LeadKart staff reactivate an owner", func(t *testing.T) {
		if r := f.AuthedJSON(t, http.MethodPost, userPath(owner2, "/departures"), owner.AccessToken,
			ports.MarkUserLeftRequest{Reason: "setup for the reactivate rank test"}); r.Status != http.StatusOK {
			t.Fatalf("owner deactivates owner2: %d %s", r.Status, r.Body)
		}
		for who, tok := range map[string]string{"admin": adminTok, "owner": owner.AccessToken} {
			r := f.AuthedJSON(t, http.MethodPost, userPath(owner2, "/reactivate"), tok, nil)
			f.WantForbidden(t, who+" reactivates an owner", r, http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired)
		}
		if u := f.GetUser(t, owner.AccessToken, owner2.MembershipID); u.Status == "active" {
			t.Errorf("owner2 reactivated by a company member")
		}
		f.StaffReactivate(t, owner.TenantID, owner2.MembershipID)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("set manager: a Manager cannot appoint themselves over an Administrator", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPut, userPath(adminM, "/manager"), mgr1Tok,
			ports.AssignUserManagerRequest{ManagerID: mgr1.MembershipID})
		f.WantForbidden(t, "manager becomes an admin's manager", r, http.StatusForbidden, insufficient)
		if u := f.GetUser(t, owner.AccessToken, adminM.MembershipID); u.ReportsTo != "" {
			t.Errorf("admin reports_to = %q after a refused appointment", u.ReportsTo)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("clear manager: a Manager cannot take a report from an equal-rank manager", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodDelete, userPath(exec, "/manager"), mgr1Tok, nil)
		f.WantForbidden(t, "manager clears an equal-rank manager's link", r, http.StatusForbidden, insufficient)
		if u := f.GetUser(t, owner.AccessToken, exec.MembershipID); u.ReportsTo != mgr2.MembershipID {
			t.Errorf("exec reports_to = %q after a refused clear, want %s", u.ReportsTo, mgr2.MembershipID)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("overrides: an Administrator cannot strip tenant.admin from an owner", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPatch, userPath(owner2, "/permission-overrides"), adminTok,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{p.Meta.TenantAdmin}})
		f.WantForbidden(t, "admin revokes tenant.admin from an owner", r, http.StatusForbidden, insufficient)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("overrides: a Manager cannot grant tenant.admin to anyone", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPatch, userPath(exec, "/permission-overrides"), mgr1Tok,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Meta.TenantAdmin}, Revoked: []string{}})
		f.WantForbidden(t, "manager grants tenant.admin", r, http.StatusForbidden, "grant_exceeds_authority")
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("set manager: a Manager cannot appoint themselves over a peer", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPut, userPath(mgr2, "/manager"), mgr1Tok,
			ports.AssignUserManagerRequest{ManagerID: mgr1.MembershipID})
		f.WantForbidden(t, "manager becomes a peer's manager", r, http.StatusForbidden, insufficient)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("super user: the sole owner can be neither demoted nor deactivated, by anyone", func(t *testing.T) {
		sole := f.RegisterAndLogin(t, "sole")
		soleOwnerRole := f.RoleIDByName(t, sole.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
		op := f.MintPlatformTokenWith(t, nil, true) // a super user is exempt from rank, never from the last-owner guard
		r := f.DoWithHeaders(t, http.MethodDelete, "/api/v1/users/"+sole.MembershipID+"/roles/"+soleOwnerRole, op, nil, hosttest.ScopeHdr(sole.TenantID))
		f.WantForbidden(t, "operator revokes the sole owner's role", r, http.StatusConflict, "last_owner_protected")
		r = f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+sole.MembershipID+"/departures", op, ports.MarkUserLeftRequest{Reason: "sole owner test"}, hosttest.ScopeHdr(sole.TenantID))
		f.WantForbidden(t, "operator deactivates the sole owner", r, http.StatusConflict, "last_owner_protected")
		if u := f.GetUser(t, sole.AccessToken, sole.MembershipID); u.Status != "active" || !slices.Contains(u.RoleIDs, soleOwnerRole) {
			t.Errorf("sole owner changed by a refused call: %+v", u)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("an Administrator cannot strip the sole owner either (rank first)", func(t *testing.T) {
		sole := f.RegisterAndLogin(t, "sole2")
		a := f.CreateMember(t, sole, "admin")
		f.AssignRole(t, sole.AccessToken, a.MembershipID, f.RoleIDByName(t, sole.AccessToken, role.SystemRoles.Tenant.Administrator))
		tok := f.LoginToken(t, a.Email, a.Password)
		ownerR := f.RoleIDByName(t, sole.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
		r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+sole.MembershipID+"/roles/"+ownerR, tok, nil)
		f.WantForbidden(t, "admin revokes the sole owner's role", r, http.StatusForbidden, insufficient)
		r = f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+sole.MembershipID+"/departures", tok, ports.MarkUserLeftRequest{Reason: "rank test"})
		f.WantForbidden(t, "admin deactivates the sole owner", r, http.StatusForbidden, insufficient)
	})
}
