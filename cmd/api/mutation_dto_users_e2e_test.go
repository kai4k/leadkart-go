//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// G2 (ADR 0074, mutations return the updated resource): every user
// write answers 200 (create: 201) with the SAME UserDto GET /users/{id} returns
// to that caller, the permission_overrides field included under the same gate.
// Reactivation is the exception: it answers the fresh temporary password, as a
// reset does (re-review 2 RR2-C1).

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f e2eFixture) userDto(t *testing.T, token, id string) ports.UserDto {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+id, token, nil)
	var dto ports.UserDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil {
		t.Fatalf("get user %s: %d %s", id, r.status, r.body)
	}
	return dto
}

// wantUserBody checks status and that the body equals the GET's, byte for byte.
func (f e2eFixture) wantUserBody(t *testing.T, label string, r httpResp, wantStatus int, token, id string) ports.UserDto {
	t.Helper()
	if r.status != wantStatus {
		t.Fatalf("%s: %d %s, want %d", label, r.status, r.body, wantStatus)
	}
	var got ports.UserDto
	if err := json.Unmarshal(r.body, &got); err != nil || got.MembershipID != id {
		t.Fatalf("%s: body %s is not the user %s (%v)", label, r.body, id, err)
	}
	if want := mustJSON(t, f.userDto(t, token, id)); mustJSON(t, got) != want {
		t.Errorf("%s: body differs from GET\n got  %s\n want %s", label, mustJSON(t, got), want)
	}
	return got
}

func TestE2E_UserMutations_AnswerTheUpdatedUser(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "userdto")
	tok := owner.AccessToken

	// create: 201, the user body, and the ids under their earlier names.
	email := "created-dto@e2e.test"
	cr := f.authedJSON(t, http.MethodPost, "/api/v1/users", tok,
		ports.CreateUserRequest{Email: email, Password: "Member-Pass-2026!dto1", FirstName: "Dto", LastName: "Made"})
	var created ports.CreateUserResponse
	if err := json.Unmarshal(cr.body, &created); err != nil || created.Email != email || created.MembershipID == "" || created.PersonID == "" {
		t.Fatalf("create user: %d %s, want 201 with the user", cr.status, cr.body)
	}
	id := created.MembershipID
	f.wantUserBody(t, "create", cr, http.StatusCreated, tok, id)

	got := f.wantUserBody(t, "profile", f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+id+"/profile", tok,
		ports.UpdateUserProfileRequest{Designation: "Rep", Department: "Sales", StatusMessage: "hi"}), http.StatusOK, tok, id)
	if got.Designation != "Rep" || got.Department != "Sales" {
		t.Errorf("profile: %+v", got)
	}

	roleID := f.roleIDByName(t, tok, role.SystemRoles.Tenant.SalesExecutive)
	got = f.wantUserBody(t, "assign role", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+id+"/roles", tok,
		ports.AssignUserRoleRequest{RoleID: roleID}), http.StatusOK, tok, id)
	if !slices.Contains(got.RoleIDs, roleID) {
		t.Errorf("assign role: role_ids %v lack %s", got.RoleIDs, roleID)
	}
	got = f.wantUserBody(t, "revoke role", f.authedJSON(t, http.MethodDelete, "/api/v1/users/"+id+"/roles/"+roleID, tok, nil), http.StatusOK, tok, id)
	if slices.Contains(got.RoleIDs, roleID) {
		t.Errorf("revoke role: role_ids %v still hold %s", got.RoleIDs, roleID)
	}

	got = f.wantUserBody(t, "set manager", f.authedJSON(t, http.MethodPut, "/api/v1/users/"+id+"/manager", tok,
		ports.AssignUserManagerRequest{ManagerID: owner.MembershipID}), http.StatusOK, tok, id)
	if got.ReportsTo != owner.MembershipID {
		t.Errorf("set manager: reports_to = %q", got.ReportsTo)
	}
	got = f.wantUserBody(t, "remove manager", f.authedJSON(t, http.MethodDelete, "/api/v1/users/"+id+"/manager", tok, nil), http.StatusOK, tok, id)
	if got.ReportsTo != "" {
		t.Errorf("remove manager: reports_to = %q", got.ReportsTo)
	}

	// overrides: the answer carries the live overrides and the NEW version, as the GET does.
	ver := f.userDto(t, tok, id).OverridesVersion
	got = f.wantUserBody(t, "overrides", f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+id+"/permission-overrides", tok,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{"inventory.catalog.read"}, Revoked: []string{}, OverridesVersion: ver}), http.StatusOK, tok, id)
	if got.PermissionOverrides == nil || got.OverridesVersion == "" || got.OverridesVersion == ver {
		t.Errorf("overrides: want the live overrides and a new version, got %+v", got)
	}

	got = f.wantUserBody(t, "deactivate", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+id+"/departures", tok,
		ports.MarkUserLeftRequest{Reason: "left the company"}), http.StatusOK, tok, id)
	if got.Status != "left" {
		t.Errorf("deactivate: status = %q", got.Status)
	}
	// reactivation answers the fresh temporary password of a person active nowhere else, shown
	// once (re-review 2 RR2-C1, ADR 0079); the user is active again.
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+id+"/reactivate", tok, nil)
	f.wantStatus(t, "reactivate", r, http.StatusCreated)
	if tp := decodeInto[ports.ReactivateUserResponse](t, r.body); tp.TemporaryPassword == "" || tp.PersonExisted {
		t.Errorf("reactivate: want a temporary password, person_existed false")
	}
	if got := f.userDto(t, tok, id).Status; got != "active" {
		t.Errorf("reactivate: status = %q", got)
	}
}
