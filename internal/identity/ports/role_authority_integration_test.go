//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0069 A5: every role command decides through the authority policy under
// the tenant lock. One scenario per forbidden case, through the real mux; each
// refused call must also leave the role exactly as it was.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_RoleCommands_PolicyDecides(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "roles")
	p := permission.IdentityPermissions
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	ownerRole := roleID(role.SystemRoles.Tenant.CompanyOwner)

	adminM := f.CreateMember(t, owner, "admin")
	f.AssignRole(t, owner.AccessToken, adminM.MembershipID, roleID(role.SystemRoles.Tenant.Administrator))
	adminTok := f.LoginToken(t, adminM.Email, adminM.Password)
	superTok := f.MintPlatformTokenWith(t, nil, true)

	rolePath := func(id, suffix string) string { return "/api/v1/roles/" + id + suffix }
	ownerBefore := f.RoleDto(t, owner.AccessToken, ownerRole)
	assertOwnerRoleIntact := func(t *testing.T) {
		t.Helper()
		got := f.RoleDto(t, owner.AccessToken, ownerRole)
		if !slices.Equal(got.Permissions, ownerBefore.Permissions) || got.Name != ownerBefore.Name || got.HierarchyLevel != ownerBefore.HierarchyLevel {
			t.Fatalf("the Company Owner role changed: %+v -> %+v", ownerBefore, got)
		}
	}

	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("system role: the platform operator cannot strip tenant.admin from Company Owner", func(t *testing.T) {
		r := f.RoleWrite(t, http.MethodPost, rolePath(ownerRole, "/permissions/revoke"), adminTok, ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin})
		f.WantForbidden(t, "operator revokes tenant.admin from Company Owner", r, http.StatusConflict, "role_system_default")
		assertOwnerRoleIntact(t)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("company Administrator is refused by the route gate on every role write", func(t *testing.T) {
		own := map[string]string{"X-HTTP-As-Company": "1"}
		for name, c := range map[string]struct {
			method, path string
			body         any
		}{
			"create":     {http.MethodPost, "/api/v1/roles", ports.CreateRoleRequest{Name: "Nope", HierarchyLevel: 60}},
			"rename":     {http.MethodPatch, rolePath(ownerRole, ""), map[string]any{"name": "Renamed Owner"}},
			"grant":      {http.MethodPost, rolePath(ownerRole, "/permissions/grant"), ports.RolePermissionRequest{Permission: p.Crm.Leads.Read}},
			"deactivate": {http.MethodPost, rolePath(ownerRole, "/deactivate"), nil},
		} {
			r := f.DoWithHeaders(t, c.method, c.path, adminTok, c.body, own)
			f.WantForbidden(t, "company Administrator "+name, r, http.StatusForbidden, "forbidden")
		}
		assertOwnerRoleIntact(t)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("system role: emptying it is refused, with {} and with []", func(t *testing.T) {
		r := f.RoleWrite(t, http.MethodPut, rolePath(ownerRole, "/permissions"), adminTok, map[string]any{})
		f.WantForbidden(t, "PUT {} on Company Owner", r, http.StatusBadRequest, "invalid_body")
		r = f.RoleWrite(t, http.MethodPut, rolePath(ownerRole, "/permissions"), adminTok, map[string]any{"permissions": nil})
		f.WantForbidden(t, "PUT null on Company Owner", r, http.StatusBadRequest, "invalid_body")
		r = f.RoleWrite(t, http.MethodPut, rolePath(ownerRole, "/permissions"), adminTok, ports.ReplaceRolePermissionsRequest{Permissions: []string{}})
		f.WantForbidden(t, "PUT [] on Company Owner", r, http.StatusConflict, "role_system_default")
		assertOwnerRoleIntact(t)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("system role: a super user may not edit, re-level, deactivate or re-parent it either", func(t *testing.T) {
		hdr := hosttest.ScopeHdr(owner.TenantID)
		for name, c := range map[string]struct {
			method, path string
			body         any
		}{
			"rename":     {http.MethodPatch, rolePath(ownerRole, ""), map[string]any{"name": "Renamed Owner"}},
			"re-level":   {http.MethodPatch, rolePath(ownerRole, ""), map[string]any{"hierarchy_level": 40}},
			"deactivate": {http.MethodPost, rolePath(ownerRole, "/deactivate"), nil},
			"grant":      {http.MethodPost, rolePath(ownerRole, "/permissions/grant"), ports.RolePermissionRequest{Permission: p.Crm.Leads.Read}},
			"revoke":     {http.MethodPost, rolePath(ownerRole, "/permissions/revoke"), ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin}},
			"replace":    {http.MethodPut, rolePath(ownerRole, "/permissions"), ports.ReplaceRolePermissionsRequest{Permissions: []string{}}},
			"set parent": {http.MethodPatch, rolePath(ownerRole, "/parent"), map[string]any{"parent_role_id": nil}},
		} {
			r := f.DoWithHeaders(t, c.method, c.path, superTok, c.body, hdr)
			f.WantForbidden(t, "super user "+name, r, http.StatusConflict, "role_system_default")
		}
		assertOwnerRoleIntact(t)
	})

	custom := func(t *testing.T, name string, level int, perms ...string) string {
		t.Helper()
		r, id := f.CreateRoleVia(t, adminTok, ports.CreateRoleRequest{Name: name, HierarchyLevel: level})
		if r.Status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, r.Status, r.Body)
		}
		if len(perms) > 0 {
			if r := f.RoleWrite(t, http.MethodPut, rolePath(id, "/permissions"), adminTok, ports.ReplaceRolePermissionsRequest{Permissions: perms}); r.Status != http.StatusOK {
				t.Fatalf("seed permissions of %s: %d %s", name, r.Status, r.Body)
			}
		}
		return id
	}

	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("deactivate: a role with an active holder is 409 role_in_use; an inactive role confers nothing (ADR 0073)", func(t *testing.T) {
		id := custom(t, "Held Role", 60)
		// The role carries a permission the holder can only get through it.
		if r := f.RoleWrite(t, http.MethodPost, rolePath(id, "/permissions/grant"), owner.AccessToken, ports.RolePermissionRequest{Permission: p.Tasks.WorkItems.Read}); r.Status != http.StatusOK {
			t.Fatalf("grant the role a permission: %d %s", r.Status, r.Body)
		}
		holder := f.CreateMember(t, owner, "holder")
		f.AssignRole(t, owner.AccessToken, holder.MembershipID, id)
		r := f.RoleWrite(t, http.MethodPost, rolePath(id, "/deactivate"), adminTok, nil)
		f.WantForbidden(t, "deactivate a held role", r, http.StatusConflict, "role_in_use")
		if e := hosttest.DecodeError(t, r.Body); e.Errors["active_holders"][0] != "1" {
			t.Errorf("holder count = %v, want 1", e.Errors)
		}
		if got := f.RoleDto(t, owner.AccessToken, id); !got.IsActive {
			t.Fatal("a refused deactivation made the role inactive")
		}
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+holder.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "role in use test"}); r.Status != http.StatusOK {
			t.Fatalf("deactivate holder: %d %s", r.Status, r.Body)
		}
		// An INACTIVE holder still holds the role: it is refused too (owner ruling 2026-11-25), and the
		// refusal says how many hold it and who.
		r = f.RoleWrite(t, http.MethodPost, rolePath(id, "/deactivate"), adminTok, nil)
		f.WantForbidden(t, "deactivate a role held by an inactive member", r, http.StatusConflict, "role_in_use")
		var inUse struct {
			Holders     *int     `json:"holders"`
			HolderNames []string `json:"holder_names"`
		}
		if err := json.Unmarshal(r.Body, &inUse); err != nil || inUse.Holders == nil || *inUse.Holders != 1 || len(inUse.HolderNames) != 1 || !strings.Contains(inUse.HolderNames[0], "holder") {
			t.Fatalf("role_in_use must carry holders=1 and the holder name: %s (%v)", r.Body, err)
		}
		if e := hosttest.DecodeError(t, r.Body); e.Errors["active_holders"][0] != "0" {
			t.Errorf("active holder count = %v, want 0", e.Errors)
		}
		// Taken off the last holder, the role goes inactive, answers the updated role, and repeating is a no-op.
		if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+holder.MembershipID+"/roles/"+id, owner.AccessToken, nil); r.Status != http.StatusOK {
			t.Fatalf("revoke the role from the inactive holder: %d %s", r.Status, r.Body)
		}
		for range 2 {
			r := f.RoleWrite(t, http.MethodPost, rolePath(id, "/deactivate"), adminTok, nil)
			if r.Status != http.StatusOK {
				t.Fatalf("deactivate with only an inactive holder: %d %s", r.Status, r.Body)
			}
			var dto ports.RoleDto
			if err := json.Unmarshal(r.Body, &dto); err != nil || dto.ID != id || dto.IsActive {
				t.Fatalf("deactivate answers the role, now inactive: %s (%v)", r.Body, err)
			}
		}
		// Nothing is deleted: the role is still readable.
		if got := f.RoleDto(t, owner.AccessToken, id); got.IsActive {
			t.Errorf("the role reads as active after deactivation: %+v", got)
		}
		// An inactive role takes no new holder and cannot be edited.
		other := f.CreateMember(t, owner, "other")
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+other.MembershipID+"/roles", adminTok, ports.AssignUserRoleRequest{RoleID: id}); r.Status != http.StatusConflict || hosttest.DecodeError(t, r.Body).Error != "role_inactive" {
			t.Errorf("assign an inactive role: %d %s, want 409 role_inactive", r.Status, r.Body)
		}
		if r := f.RoleWrite(t, http.MethodPatch, rolePath(id, ""), adminTok, ports.UpdateRoleRequest{Name: "Edited while inactive"}); r.Status != http.StatusConflict || hosttest.DecodeError(t, r.Body).Error != "role_inactive" {
			t.Errorf("edit an inactive role: %d %s, want 409 role_inactive", r.Status, r.Body)
		}
		// A role that nobody holds can come back, and an active role takes holders again.
		if r := f.RoleWrite(t, http.MethodPost, rolePath(id, "/reactivate"), adminTok, nil); r.Status != http.StatusOK {
			t.Fatalf("reactivate the role: %d %s", r.Status, r.Body)
		}
		f.AssignRole(t, owner.AccessToken, holder.MembershipID, id)
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("parent: must be strictly more senior; the key is required; null clears", func(t *testing.T) {
		child := custom(t, "Child Role", 60)
		peer := custom(t, "Peer Role", 60)
		senior := custom(t, "Senior Role", 40)
		r := f.RoleWrite(t, http.MethodPatch, rolePath(child, "/parent"), adminTok, map[string]any{"parent_role_id": peer})
		f.WantForbidden(t, "equal-level parent", r, http.StatusUnprocessableEntity, "role_parent_not_eligible")
		r = f.RoleWrite(t, http.MethodPatch, rolePath(child, "/parent"), adminTok, map[string]any{"parent_role_id": "01a1f625-2aff-792d-ba5e-4ecb47aeda99"})
		f.WantForbidden(t, "unknown parent", r, http.StatusUnprocessableEntity, "role_parent_not_eligible")
		r = f.RoleWrite(t, http.MethodPatch, rolePath(child, "/parent"), adminTok, map[string]any{"parent_role_id": senior})
		if r.Status != http.StatusOK {
			t.Fatalf("senior parent: %d %s", r.Status, r.Body)
		}
		r = f.RoleWrite(t, http.MethodPatch, rolePath(child, "/parent"), adminTok, map[string]any{})
		f.WantForbidden(t, "PATCH parent {}", r, http.StatusBadRequest, "invalid_body")
		if got := f.RoleDto(t, owner.AccessToken, child).ParentRoleID; got != senior {
			t.Errorf("parent = %q after a refused {}, want %s", got, senior)
		}
		r = f.RoleWrite(t, http.MethodPatch, rolePath(child, "/parent"), adminTok, map[string]any{"parent_role_id": nil})
		if r.Status != http.StatusOK {
			t.Fatalf("explicit null clears: %d %s", r.Status, r.Body)
		}
		if got := f.RoleDto(t, owner.AccessToken, child).ParentRoleID; got != "" {
			t.Errorf("parent = %q after null, want none", got)
		}
		// create under a parent that is not strictly more senior than the new role
		rr, _ := f.CreateRoleVia(t, adminTok, ports.CreateRoleRequest{Name: "Under Peer", HierarchyLevel: 60, ParentRoleID: peer})
		f.WantForbidden(t, "create under an equal-level parent", rr, http.StatusUnprocessableEntity, "role_parent_not_eligible")
	})
}
