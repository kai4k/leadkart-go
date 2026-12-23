//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) CustomRole(t *testing.T, token, name string, level int) string {
	t.Helper()
	r, id := f.CreateRoleVia(t, token, ports.CreateRoleRequest{Name: name, HierarchyLevel: level})
	if r.Status != http.StatusCreated {
		t.Fatalf("create role %s: %d %s", name, r.Status, r.Body)
	}
	return id
}

func (f HTTPFixture) GrantRolePerm(t *testing.T, token, roleID, perm string) HttpResp {
	t.Helper()
	return f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+roleID+"/permissions/grant", token, ports.RolePermissionRequest{Permission: perm})
}

func (f HTTPFixture) SetManager(t *testing.T, token, memberID, managerID string) {
	t.Helper()
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+memberID+"/manager", token, ports.AssignUserManagerRequest{ManagerID: managerID}); r.Status != http.StatusOK {
		t.Fatalf("set manager of %s: %d %s", memberID, r.Status, r.Body)
	}
}
