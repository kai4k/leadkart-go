//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0074: a write answers the GET-identical resource only to a caller who
// passes the GET's own gate; a caller who may write but not read gets 204 (a
// create: 201 with {"id"}), never the resource and never an error.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// writerWith creates a Sales Manager (it outranks executives and holds the
// directory views) that additionally holds granted and loses revoked by
// override, and logs it in.
func (f e2eFixture) writerWith(t *testing.T, owner registeredTenant, prefix string, granted, revoked []string) (createdMember, string) {
	t.Helper()
	m := f.createMember(t, owner, prefix)
	f.assignRole(t, owner.AccessToken, m.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	f.grantOverrides(t, owner.AccessToken, m.membershipID, granted, revoked)
	return m, f.loginToken(t, m.email, m.password)
}

func (f e2eFixture) want204(t *testing.T, label string, r httpResp) {
	t.Helper()
	if r.status != http.StatusNoContent || len(r.body) != 0 {
		t.Errorf("%s: %d %q, want 204 with no body (the caller may write but not read)", label, r.status, r.body)
	}
}

func TestE2E_UserWrites_WithoutViewPermission_Answer204(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "viewgate")
	p := permission.IdentityPermissions
	target := f.createMember(t, owner, "vgtarget")
	f.assignRole(t, owner.AccessToken, target.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))

	// users.view revoked: every write on ANOTHER user commits and answers no body.
	_, tok := f.writerWith(t, owner, "vgwriter",
		[]string{p.Users.Deactivate, p.Users.Update, p.Roles.Assign, p.Roles.Revoke}, []string{p.Users.View})
	f.want204(t, "deactivate", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+target.membershipID+"/departures", tok,
		ports.MarkUserLeftRequest{Reason: "left the company"}))
	if got := f.userDto(t, owner.AccessToken, target.membershipID).Status; got != "left" {
		t.Errorf("the 204 write did not commit: status = %q", got)
	}
	// Reactivation answers a temporary password, never the user, and is the Administrator tier's
	// (re-review 2 RR2-C1): the owner puts the target back for the writes below.
	f.wantStatus(t, "reactivate", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+target.membershipID+"/reactivate", owner.AccessToken, nil), http.StatusCreated)
	f.want204(t, "profile of another", f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+target.membershipID+"/profile", tok,
		ports.UpdateUserProfileRequest{Designation: "Rep", Department: "Sales", StatusMessage: "hi"}))
	// a role whose every permission the Sales Manager writer holds (ADR 0069 grant authority): the
	// Purchase Executive carries the purchase.* permissions since feat/purchase, a Sales Manager none
	execRole := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.OfficeExecutive)
	f.want204(t, "assign role", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+target.membershipID+"/roles", tok,
		ports.AssignUserRoleRequest{RoleID: execRole}))
	f.want204(t, "revoke role", f.authedJSON(t, http.MethodDelete, "/api/v1/users/"+target.membershipID+"/roles/"+execRole, tok, nil))

	// a write on the caller's OWN user passes the GET's self-or-view gate: the body is returned.
	w, wtok := f.writerWith(t, owner, "vgself", []string{p.Users.Update}, []string{p.Users.View})
	f.wantUserBody(t, "own profile", f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+w.membershipID+"/profile", wtok,
		ports.UpdateUserProfileRequest{Designation: "Me", Department: "Sales", StatusMessage: "hi"}), http.StatusOK, wtok, w.membershipID)
}

func TestE2E_TenantWrites_WithoutViewPermission_Answer204(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "tviewgate")
	p := permission.IdentityPermissions
	_, tok := f.writerWith(t, owner, "tvgwriter", []string{p.Tenants.Update}, []string{p.Tenants.View})
	r := f.authedJSON(t, http.MethodPatch, "/api/v1/tenants/"+owner.TenantID+"/profile", tok,
		map[string]any{"legal_name": "Gate Legal Pvt Ltd", "display_name": "Gate Display"})
	f.want204(t, "tenant profile", r)
	if got := jsonObject(t, f.authedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID, owner.AccessToken, nil))["legal_name"]; got != "Gate Legal Pvt Ltd" {
		t.Errorf("the 204 write did not commit: legal_name = %v", got)
	}
}
