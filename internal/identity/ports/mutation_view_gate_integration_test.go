//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0074: a write answers the GET-identical resource only to a caller who
// passes the GET's own gate; a caller who may write but not read gets 204 (a
// create: 201 with {"id"}), never the resource and never an error.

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

func TestHTTP_UserWrites_WithoutViewPermission_Answer204(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "viewgate")
	p := permission.IdentityPermissions
	target := f.CreateMember(t, owner, "vgtarget")
	f.AssignRole(t, owner.AccessToken, target.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))

	// users.view revoked: every write on ANOTHER user commits and answers no body.
	_, tok := f.WriterWith(t, owner, "vgwriter",
		[]string{p.Users.Deactivate, p.Users.Update, p.Roles.Assign, p.Roles.Revoke}, []string{p.Users.View})
	f.Want204(t, "deactivate", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+target.MembershipID+"/departures", tok,
		ports.MarkUserLeftRequest{Reason: "left the company"}))
	if got := f.UserDto(t, owner.AccessToken, target.MembershipID).Status; got != "left" {
		t.Errorf("the 204 write did not commit: status = %q", got)
	}
	// Reactivation answers a temporary password, never the user, and is the Administrator tier's
	// (re-review 2 RR2-C1): the owner puts the target back for the writes below.
	f.WantStatus(t, "reactivate", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+target.MembershipID+"/reactivate", owner.AccessToken, nil), http.StatusCreated)
	f.Want204(t, "profile of another", f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+target.MembershipID+"/profile", tok,
		ports.UpdateUserProfileRequest{Designation: "Rep", Department: "Sales", StatusMessage: "hi"}))
	// a role whose every permission the Sales Manager writer holds (ADR 0069 grant authority): the
	// Purchase Executive carries the purchase.* permissions since feat/purchase, a Sales Manager none
	execRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.OfficeExecutive)
	f.Want204(t, "assign role", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+target.MembershipID+"/roles", tok,
		ports.AssignUserRoleRequest{RoleID: execRole}))
	f.Want204(t, "revoke role", f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+target.MembershipID+"/roles/"+execRole, tok, nil))

	// a write on the caller's OWN user passes the GET's self-or-view gate: the body is returned.
	w, wtok := f.WriterWith(t, owner, "vgself", []string{p.Users.Update}, []string{p.Users.View})
	f.WantUserBody(t, "own profile", f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+w.MembershipID+"/profile", wtok,
		ports.UpdateUserProfileRequest{Designation: "Me", Department: "Sales", StatusMessage: "hi"}), http.StatusOK, wtok, w.MembershipID)
}

func TestHTTP_TenantWrites_WithoutViewPermission_Answer204(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "tviewgate")
	p := permission.IdentityPermissions
	_, tok := f.WriterWith(t, owner, "tvgwriter", []string{p.Tenants.Update}, []string{p.Tenants.View})
	r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+owner.TenantID+"/profile", tok,
		map[string]any{"legal_name": "Gate Legal Pvt Ltd", "display_name": "Gate Display"})
	f.Want204(t, "tenant profile", r)
	if got := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID, owner.AccessToken, nil))["legal_name"]; got != "Gate Legal Pvt Ltd" {
		t.Errorf("the 204 write did not commit: legal_name = %v", got)
	}
}
