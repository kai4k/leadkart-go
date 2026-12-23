//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// G2 (ADR 0074, mutations return the updated resource): every user
// write answers 200 (create: 201) with the SAME UserDto GET /users/{id} returns
// to that caller, the permission_overrides field included under the same gate.
// Reactivation is the exception: it answers the fresh temporary password, as a
// reset does (re-review 2 RR2-C1).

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

func TestHTTP_UserMutations_AnswerTheUpdatedUser(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "userdto")
	tok := owner.AccessToken

	// create: 201, the user body, and the ids under their earlier names.
	email := "created-dto@http.test"
	cr := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", tok,
		ports.CreateUserRequest{Email: email, Password: "Member-Pass-2026!dto1", FirstName: "Dto", LastName: "Made"})
	var created ports.CreateUserResponse
	if err := json.Unmarshal(cr.Body, &created); err != nil || created.Email != email || created.MembershipID == "" || created.PersonID == "" {
		t.Fatalf("create user: %d %s, want 201 with the user", cr.Status, cr.Body)
	}
	id := created.MembershipID
	f.WantUserBody(t, "create", cr, http.StatusCreated, tok, id)

	got := f.WantUserBody(t, "profile", f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+id+"/profile", tok,
		ports.UpdateUserProfileRequest{Designation: "Rep", Department: "Sales", StatusMessage: "hi"}), http.StatusOK, tok, id)
	if got.Designation != "Rep" || got.Department != "Sales" {
		t.Errorf("profile: %+v", got)
	}

	roleID := f.RoleIDByName(t, tok, role.SystemRoles.Tenant.SalesExecutive)
	got = f.WantUserBody(t, "assign role", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+id+"/roles", tok,
		ports.AssignUserRoleRequest{RoleID: roleID}), http.StatusOK, tok, id)
	if !slices.Contains(got.RoleIDs, roleID) {
		t.Errorf("assign role: role_ids %v lack %s", got.RoleIDs, roleID)
	}
	got = f.WantUserBody(t, "revoke role", f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+id+"/roles/"+roleID, tok, nil), http.StatusOK, tok, id)
	if slices.Contains(got.RoleIDs, roleID) {
		t.Errorf("revoke role: role_ids %v still hold %s", got.RoleIDs, roleID)
	}

	got = f.WantUserBody(t, "set manager", f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+id+"/manager", tok,
		ports.AssignUserManagerRequest{ManagerID: owner.MembershipID}), http.StatusOK, tok, id)
	if got.ReportsTo != owner.MembershipID {
		t.Errorf("set manager: reports_to = %q", got.ReportsTo)
	}
	got = f.WantUserBody(t, "remove manager", f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+id+"/manager", tok, nil), http.StatusOK, tok, id)
	if got.ReportsTo != "" {
		t.Errorf("remove manager: reports_to = %q", got.ReportsTo)
	}

	// overrides: the answer carries the live overrides and the NEW version, as the GET does.
	ver := f.UserDto(t, tok, id).OverridesVersion
	got = f.WantUserBody(t, "overrides", f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+id+"/permission-overrides", tok,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{"inventory.catalog.read"}, Revoked: []string{}, OverridesVersion: ver}), http.StatusOK, tok, id)
	if got.PermissionOverrides == nil || got.OverridesVersion == "" || got.OverridesVersion == ver {
		t.Errorf("overrides: want the live overrides and a new version, got %+v", got)
	}

	got = f.WantUserBody(t, "deactivate", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+id+"/departures", tok,
		ports.MarkUserLeftRequest{Reason: "left the company"}), http.StatusOK, tok, id)
	if got.Status != "left" {
		t.Errorf("deactivate: status = %q", got.Status)
	}
	// reactivation answers the fresh temporary password of this company's login, shown once
	// (re-review 2 RR2-C1, ADR 0079 as amended 2026-12-09); the user is active again.
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+id+"/reactivate", tok, nil)
	f.WantStatus(t, "reactivate", r, http.StatusCreated)
	if tp := hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body); tp.TemporaryPassword == "" {
		t.Errorf("reactivate: want a temporary password")
	}
	if got := f.UserDto(t, tok, id).Status; got != "active" {
		t.Errorf("reactivate: status = %q", got)
	}
}
