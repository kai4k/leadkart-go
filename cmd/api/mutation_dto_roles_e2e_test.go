//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// G2 (ADR 0074, mutations return the updated resource): every role
// write answers 200 (create: 201) with the SAME RoleDto GET /roles/{id} returns.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// wantRoleBody decodes a role-write answer, checks the status and that the body is
// exactly what the GET returns afterwards.
func (f e2eFixture) wantRoleBody(t *testing.T, label string, r httpResp, wantStatus int, token, id string) ports.RoleDto {
	t.Helper()
	if r.status != wantStatus {
		t.Fatalf("%s: %d %s, want %d", label, r.status, r.body, wantStatus)
	}
	var got ports.RoleDto
	if err := json.Unmarshal(r.body, &got); err != nil || got.ID != id {
		t.Fatalf("%s: body %s is not the role %s (%v)", label, r.body, id, err)
	}
	want := f.roleDto(t, token, id)
	// member_count follows the CALLER's roster right (C4-1): the write is made by the platform operator,
	// the GET by the company's owner, so the count may differ in presence; every other field is the same.
	want.MemberCount, got.MemberCount = nil, nil
	if gb, _ := json.Marshal(got); string(gb) != mustJSON(t, want) {
		t.Errorf("%s: body differs from GET\n got  %s\n want %s", label, gb, mustJSON(t, want))
	}
	return got
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestE2E_RoleMutations_AnswerTheUpdatedRole(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "roledto")
	tok := owner.AccessToken

	r := f.roleWrite(t, http.MethodPost, "/api/v1/roles", tok, ports.CreateRoleRequest{Name: "Dto Role", HierarchyLevel: 40})
	var created ports.RoleDto
	if err := json.Unmarshal(r.body, &created); err != nil || created.ID == "" {
		t.Fatalf("create: %d %s, want 201 with the role (id)", r.status, r.body)
	}
	// pre-launch: no compatibility alias; the role's id is `id` and only `id`.
	if _, alias := jsonObject(t, r)["role_id"]; alias {
		t.Errorf("create: body carries the retired role_id alias: %s", r.body)
	}
	id := created.ID
	f.wantRoleBody(t, "create", r, http.StatusCreated, tok, id)

	got := f.wantRoleBody(t, "update", f.roleWrite(t, http.MethodPatch, "/api/v1/roles/"+id, tok,
		ports.UpdateRoleRequest{Name: "Dto Role 2"}), http.StatusOK, tok, id)
	if got.Name != "Dto Role 2" {
		t.Errorf("update name = %q", got.Name)
	}

	const perm = "inventory.catalog.read"
	got = f.wantRoleBody(t, "grant", f.roleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/grant", tok,
		ports.RolePermissionRequest{Permission: perm}), http.StatusOK, tok, id)
	if !slices.Contains(got.Permissions, perm) {
		t.Errorf("grant: permissions %v lack %s", got.Permissions, perm)
	}
	got = f.wantRoleBody(t, "revoke", f.roleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/revoke", tok,
		ports.RolePermissionRequest{Permission: perm}), http.StatusOK, tok, id)
	if slices.Contains(got.Permissions, perm) {
		t.Errorf("revoke: permissions %v still hold %s", got.Permissions, perm)
	}
	got = f.wantRoleBody(t, "replace permissions", f.roleWrite(t, http.MethodPut, "/api/v1/roles/"+id+"/permissions", tok,
		ports.ReplaceRolePermissionsRequest{Permissions: []string{perm}}), http.StatusOK, tok, id)
	if !slices.Contains(got.Permissions, perm) {
		t.Errorf("replace: permissions %v lack %s", got.Permissions, perm)
	}

	parent := f.customRole(t, tok, "Dto Parent", 30)
	got = f.wantRoleBody(t, "set parent", f.roleWrite(t, http.MethodPatch, "/api/v1/roles/"+id+"/parent", tok,
		ports.SetRoleParentRequest{ParentRoleID: &parent}), http.StatusOK, tok, id)
	if got.ParentRoleID != parent {
		t.Errorf("set parent: parent_role_id = %q, want %q", got.ParentRoleID, parent)
	}
	got = f.wantRoleBody(t, "deactivate", f.roleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/deactivate", tok, nil), http.StatusOK, tok, id)
	if got.IsActive {
		t.Error("deactivate: is_active still true")
	}
}
