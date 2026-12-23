//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// G2 (ADR 0074, mutations return the updated resource): every role
// write answers 200 (create: 201) with the SAME RoleDto GET /roles/{id} returns.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_RoleMutations_AnswerTheUpdatedRole(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "roledto")
	tok := owner.AccessToken

	r := f.RoleWrite(t, http.MethodPost, "/api/v1/roles", tok, ports.CreateRoleRequest{Name: "Dto Role", HierarchyLevel: 40})
	var created ports.RoleDto
	if err := json.Unmarshal(r.Body, &created); err != nil || created.ID == "" {
		t.Fatalf("create: %d %s, want 201 with the role (id)", r.Status, r.Body)
	}
	// pre-launch: no compatibility alias; the role's id is `id` and only `id`.
	if _, alias := hosttest.JsonObject(t, r)["role_id"]; alias {
		t.Errorf("create: body carries the retired role_id alias: %s", r.Body)
	}
	id := created.ID
	f.WantRoleBody(t, "create", r, http.StatusCreated, tok, id)

	got := f.WantRoleBody(t, "update", f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+id, tok,
		ports.UpdateRoleRequest{Name: "Dto Role 2"}), http.StatusOK, tok, id)
	if got.Name != "Dto Role 2" {
		t.Errorf("update name = %q", got.Name)
	}

	const perm = "inventory.catalog.read"
	got = f.WantRoleBody(t, "grant", f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/grant", tok,
		ports.RolePermissionRequest{Permission: perm}), http.StatusOK, tok, id)
	if !slices.Contains(got.Permissions, perm) {
		t.Errorf("grant: permissions %v lack %s", got.Permissions, perm)
	}
	got = f.WantRoleBody(t, "revoke", f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/revoke", tok,
		ports.RolePermissionRequest{Permission: perm}), http.StatusOK, tok, id)
	if slices.Contains(got.Permissions, perm) {
		t.Errorf("revoke: permissions %v still hold %s", got.Permissions, perm)
	}
	got = f.WantRoleBody(t, "replace permissions", f.RoleWrite(t, http.MethodPut, "/api/v1/roles/"+id+"/permissions", tok,
		ports.ReplaceRolePermissionsRequest{Permissions: []string{perm}}), http.StatusOK, tok, id)
	if !slices.Contains(got.Permissions, perm) {
		t.Errorf("replace: permissions %v lack %s", got.Permissions, perm)
	}

	parent := f.CustomRole(t, tok, "Dto Parent", 30)
	got = f.WantRoleBody(t, "set parent", f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+id+"/parent", tok,
		ports.SetRoleParentRequest{ParentRoleID: &parent}), http.StatusOK, tok, id)
	if got.ParentRoleID != parent {
		t.Errorf("set parent: parent_role_id = %q, want %q", got.ParentRoleID, parent)
	}
	got = f.WantRoleBody(t, "deactivate", f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/deactivate", tok, nil), http.StatusOK, tok, id)
	if got.IsActive {
		t.Error("deactivate: is_active still true")
	}
}
