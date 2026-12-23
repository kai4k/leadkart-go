//go:build integration

// arch-test:no-timeout-needed — newAttackWorld / newHTTPFixture bound their own startup (testcontainers wait
// strategy plus the 90s context in startWiredPostgresForHTTP); per-request HTTP uses t.Context().

// Role writes are LeadKart platform authority (ADR 0073 addendum), so the rank ladder, the grant ceiling and
// the holder rules of the role commands bind PLATFORM actors: an impersonation session (Admin-equivalent) and
// the platform operator holding platform.roles.manage (exempt, but never over ownership). These are the
// end-to-end proofs of that, plus the platform tenant's own staff (G2l).

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// An impersonation session acts on every holder: a role an Administrator or an owner holds cannot be
// edited, re-levelled, emptied or deleted by it (403 insufficient_rank, before role_in_use), and nothing
// changes.
func TestAttack_PlatformActors_ImpersonationActsOnEveryHolder(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f, own := w.F, w.Owner.AccessToken
	p := permission.IdentityPermissions
	var rows []hosttest.Attack
	for _, c := range []struct{ name, holder string }{{"Held By Admin", "admin"}, {"Held By Owner", "owner2"}} {
		id := f.CustomRole(t, own, c.name, 20)
		if r := f.GrantRolePerm(t, own, id, p.Inventory.Catalog.Read); r.Status != http.StatusOK {
			t.Fatalf("seed the permission of %s: %d %s", c.name, r.Status, r.Body)
		}
		f.AssignRole(t, own, w.Mid(t, c.holder), id)
		base := "/api/v1/roles/" + id
		row := func(what, method, path string, body any) {
			rows = append(rows, hosttest.Attack{Who: "session", What: what + " (" + c.name + ")", Method: method, Path: path, Body: body, Status: http.StatusForbidden, Code: "insufficient_rank"})
		}
		row("grant", http.MethodPost, base+"/permissions/grant", ports.RolePermissionRequest{Permission: p.Tasks.WorkItems.Read})
		row("revoke", http.MethodPost, base+"/permissions/revoke", ports.RolePermissionRequest{Permission: p.Inventory.Catalog.Read})
		row("replace", http.MethodPut, base+"/permissions", ports.ReplaceRolePermissionsRequest{Permissions: []string{p.Crm.Leads.Read}})
		row("re-level", http.MethodPatch, base, map[string]any{"hierarchy_level": 25})
		row("deactivate", http.MethodPost, base+"/deactivate", nil)
	}
	session := w.ImpersonationToken(t)
	for i := range rows {
		rows[i].Tok = session
	}
	w.AssertRows(t, rows)
}

// The level ladder for an impersonation session (Admin-equivalent, rank 10): it cannot create or re-level a
// role to its own level or above, and a level outside [1, 99] is role_invalid.
func TestAttack_PlatformActors_ImpersonationLevelLadder(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	session := w.ImpersonationToken(t)
	shell := "/api/v1/roles/" + w.Roles[hosttest.ShellRoleName]
	var rows []hosttest.Attack
	for _, lvl := range []int{10, 5, 1} {
		rows = append(rows,
			hosttest.Attack{Tok: session, Who: "session", What: "re-level to a level at or above the session", Method: http.MethodPatch, Path: shell, Body: map[string]any{"hierarchy_level": lvl}, Status: http.StatusForbidden, Code: "insufficient_rank"},
			hosttest.Attack{Tok: session, Who: "session", What: "create at a level at or above the session", Method: http.MethodPost, Path: "/api/v1/roles", Body: map[string]any{"name": "Ladder", "hierarchy_level": lvl}, Status: http.StatusForbidden, Code: "insufficient_rank"})
	}
	for _, lvl := range []int{0, 100, -1} {
		rows = append(rows,
			hosttest.Attack{Tok: session, Who: "session", What: "re-level outside [1, 99]", Method: http.MethodPatch, Path: shell, Body: map[string]any{"hierarchy_level": lvl}, Status: http.StatusUnprocessableEntity, Code: "role_invalid"},
			hosttest.Attack{Tok: session, Who: "session", What: "create outside [1, 99]", Method: http.MethodPost, Path: "/api/v1/roles", Body: map[string]any{"name": "Ladder", "hierarchy_level": lvl}, Status: http.StatusUnprocessableEntity, Code: "role_invalid"})
	}
	w.AssertRows(t, rows)
}

// The platform operator (exempt in every tenant, but never over ownership) cannot take tenant.admin off a
// custom role, nor delete or restore a role that carries it: tenant.admin is conferred and removed only with
// platform.tenants.ownership.
func TestHTTP_PlatformOperator_WithoutOwnership_CannotTouchTenantAdminOnARole(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "opnoown")
	p := permission.IdentityPermissions
	own := owner.AccessToken
	role := f.CustomRole(t, own, "Carries Admin", 60)
	base := "/api/v1/roles/" + role
	// The platform super user (the only platform tier above ownership) puts tenant.admin on the role.
	super := f.MintPlatformTokenWith(t, nil, true)
	hdr := hosttest.ScopeHdr(owner.TenantID)
	if r := f.DoWithHeaders(t, http.MethodPost, base+"/permissions/grant", super, ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin}, hdr); r.Status != http.StatusOK {
		t.Fatalf("super user grants tenant.admin to the role: %d %s", r.Status, r.Body)
	}
	unchanged := func(t *testing.T, active bool) {
		t.Helper()
		got := f.RoleDto(t, own, role)
		has := false
		for _, n := range got.Permissions {
			has = has || n == p.Meta.TenantAdmin
		}
		if !has || got.IsActive != active {
			t.Fatalf("a refused call changed the role: tenant.admin=%v active=%v, want true/%v", has, got.IsActive, active)
		}
	}
	refused := func(what string, r hosttest.HttpResp) {
		t.Helper()
		// The ownership refusal, not a gate 403: the operator reached the policy and was stopped there.
		f.WantForbidden(t, what, r, http.StatusForbidden, "ownership_authority_required")
	}
	refused("revoke tenant.admin", f.RoleWrite(t, http.MethodPost, base+"/permissions/revoke", own, ports.RolePermissionRequest{Permission: p.Meta.TenantAdmin}))
	refused("replace the permissions without tenant.admin", f.RoleWrite(t, http.MethodPut, base+"/permissions", own, ports.ReplaceRolePermissionsRequest{Permissions: []string{p.Crm.Leads.Read}}))
	refused("deactivate a role carrying tenant.admin", f.RoleWrite(t, http.MethodPost, base+"/deactivate", own, nil))
	unchanged(t, true)
	// The super user may delete it; the operator cannot bring it back.
	if r := f.DoWithHeaders(t, http.MethodPost, base+"/deactivate", super, nil, hdr); r.Status != http.StatusOK {
		t.Fatalf("super user deactivates the role: %d %s", r.Status, r.Body)
	}
	refused("reactivate a role carrying tenant.admin", f.RoleWrite(t, http.MethodPost, base+"/reactivate", own, nil))
	unchanged(t, false)
}

// LeadKart's own staff manage LeadKart's roles: the platform tenant's owner (not a super user, no
// platform.roles.manage) creates, edits and deletes a role inside the platform tenant, as before the
// ruling; a company owner still cannot (G2l S1).
func TestHTTP_PlatformTenantOwner_ManagesLeadKartRoles(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	platform := f.RegisterPlatformTenant(t)
	company := f.RegisterAndLogin(t, "acmeown")
	tok := platform.AccessToken

	r, id := f.CreateRoleVia(t, tok, ports.CreateRoleRequest{Name: "LeadKart Support", HierarchyLevel: 60})
	if r.Status != http.StatusCreated {
		t.Fatalf("platform-tenant owner creates a role: %d %s, want 201", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/roles/"+id, tok, ports.UpdateRoleRequest{Name: "LeadKart Support L2"}, nil); r.Status != http.StatusOK {
		t.Fatalf("platform-tenant owner renames it: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/grant", tok, ports.RolePermissionRequest{Permission: permission.IdentityPermissions.Crm.Leads.Read}, nil); r.Status != http.StatusOK {
		t.Fatalf("platform-tenant owner grants on it: %d %s", r.Status, r.Body)
	}
	// The owner self-holder exemption (rank 0 may edit a role it holds itself): a super user gives the
	// owner the role, and the owner still edits it.
	super := f.MintPlatformTokenWith(t, nil, true)
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+platform.MembershipID+"/roles", super, ports.AssignUserRoleRequest{RoleID: id}, hosttest.ScopeHdr(platform.TenantID)); r.Status != http.StatusOK {
		t.Fatalf("a super user gives the platform owner the role: %d %s", r.Status, r.Body)
	}
	tok = f.LoginToken(t, "platform-owner@http.test", "Correct-Horse-Battery-9!platform")
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/grant", tok, ports.RolePermissionRequest{Permission: permission.IdentityPermissions.Crm.Leads.ReadAll}, nil); r.Status != http.StatusOK {
		t.Fatalf("platform-tenant owner edits a role it holds itself: %d %s, want 200", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodDelete, "/api/v1/users/"+platform.MembershipID+"/roles/"+id, super, nil, hosttest.ScopeHdr(platform.TenantID)); r.Status != http.StatusOK {
		t.Fatalf("a super user takes the role off the platform owner: %d %s", r.Status, r.Body)
	}
	tok = f.LoginToken(t, "platform-owner@http.test", "Correct-Horse-Battery-9!platform") // the edit and the revoke rotated the holder's stamp
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles/"+id+"/deactivate", tok, nil, nil); r.Status != http.StatusOK {
		t.Fatalf("platform-tenant owner deletes it: %d %s", r.Status, r.Body)
	}
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", company.AccessToken, ports.CreateRoleRequest{Name: "Company Role", HierarchyLevel: 60}, hosttest.AsCompanyHdr); r.Status != http.StatusForbidden {
		t.Fatalf("a company owner creates a role: %d %s, want 403", r.Status, r.Body)
	}
}
