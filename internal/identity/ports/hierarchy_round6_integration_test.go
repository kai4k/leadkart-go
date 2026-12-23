//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureWith → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — the cascade crosses the real forwarder, router and
// Postgres; a virtual clock cannot order them.

// Hierarchy round 6 policy rules, end to end on the attack world: a no-op
// overrides save changes nothing for the member, an Administrator approves
// user-lifecycle names without holding them, and an owner edits a custom role
// they hold.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Round6_AnUnchangedOverridesSaveRotatesNothing(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorldWith(t, true)
	f := w.F
	p := permission.IdentityPermissions
	m, tok := w.Spawn(t, "noop", w.Roles[role.SystemRoles.Tenant.SalesExecutive])
	ownerTok := w.Owner.AccessToken
	alive := func(what string) {
		t.Helper()
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tok, nil); r.Status != http.StatusOK {
			t.Fatalf("%s: the member's token answers %d %s, want 200", what, r.Status, r.Body)
		}
	}
	alive("before any save")
	for i := range 3 {
		r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+m.MembershipID+"/permission-overrides", ownerTok,
			ports.ReplaceUserPermissionOverridesRequest{Granted: hosttest.AtkRoutePerms(), Revoked: []string{}})
		if r.Status != http.StatusOK {
			t.Fatalf("identical save %d: %d %s", i, r.Status, r.Body)
		}
		f.EvictStamp(t, m.PersonID) // as the cascade would: the stored stamp is what the next request is checked against
		alive("after an identical save")
	}
	f.GrantOverrides(t, ownerTok, m.MembershipID, append(hosttest.AtkRoutePerms(), p.Crm.Leads.Assign), nil)
	f.EvictStamp(t, m.PersonID)
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tok, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "stale_token" {
		t.Fatalf("after a real change the old token answers %d %s, want 401 stale_token", r.Status, r.Body)
	}
}

func TestHTTP_Round6_AnAdministratorApprovesTheUserLifecycleWithoutHoldingIt(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	approve := func(who, id string) hosttest.HttpResp {
		return w.F.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+id+"/approve", w.Tok(t, who), ports.ApprovePermissionRequestRequest{DecisionReason: "round 6"})
	}
	// adminRO is an Administrator whose tenant.admin was revoked: it holds none of these names.
	// identity.users.create left this list with the owner ruling of 2026-11-21 (admin-tier-only: it is requested by, and approved for, the Administrator tier alone; see TestAttack_AddUsers_*).
	for _, perm := range []string{p.Users.Update, p.Users.Deactivate, p.Users.Reactivate, p.Users.Unlock} {
		id := w.SubmitFor(t, "exec2", perm)
		if r := approve("adminRO", id); r.Status != http.StatusOK {
			t.Errorf("an Administrator approves %s without holding it: %d %s, want 200", perm, r.Status, r.Body)
		}
		if got := w.RequestState(t, id); got != "approved" {
			t.Errorf("%s: request is %s, want approved", perm, got)
		}
		w.ResetGrants(t, "exec2")
	}
	var rows []hosttest.Attack
	for _, perm := range []string{p.Roles.Assign, p.Users.UpdatePermissions, p.Orders.Payments.Record} {
		id := w.SubmitFor(t, "exec2", perm)
		rows = append(rows, hosttest.Attack{Who: "adminRO", What: "approve " + perm + " (must-hold)", Method: http.MethodPost,
			Path: "/api/v1/permission-requests/" + id + "/approve", Body: ports.ApprovePermissionRequestRequest{DecisionReason: "round 6"},
			Status: http.StatusForbidden, Code: "grant_exceeds_authority"})
	}
	w.AssertRows(t, rows)
}

// Role writes are LeadKart platform authority (ADR 0073 addendum): the platform operator edits a custom role
// that people hold, a company owner who holds it is still refused by the gate (the owner self-holder
// exemption of the policy is only reachable inside the platform tenant; the platform owner editing a role
// it holds is covered by TestHTTP_PlatformTenantOwner_ManagesLeadKartRoles).
func TestHTTP_Round6_AnOwnerEditsACustomRoleTheyHold(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	custom := w.Roles[hosttest.CustomRoleName]
	// The world's custom role holds identity.users.create as stale data (owner ruling 2026-11-21:
	// a role below the Administrator tier may not contain it). It cannot be assigned, and an edit
	// that would leave it in the role is refused, until it is removed; removing it is allowed.
	if r := w.F.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+custom+"/permissions/grant", w.Owner.AccessToken, ports.RolePermissionRequest{Permission: p.Crm.Leads.Read}); r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != "admin_tier_required" {
		t.Fatalf("grant on a role that still holds the stale permission: %d %s, want 403 admin_tier_required", r.Status, r.Body)
	}
	if r := w.F.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+custom+"/permissions/revoke", w.Owner.AccessToken, ports.RolePermissionRequest{Permission: p.Users.Create}); r.Status != http.StatusOK {
		t.Fatalf("remove the stale permission from the role: %d %s, want 200", r.Status, r.Body)
	}
	w.F.AssignRole(t, w.Owner.AccessToken, w.Mid(t, "owner2"), custom)
	w.Relogin(t, "owner2")
	// The platform operator is not a holder: it edits a role the second owner holds.
	if r := w.F.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+custom+"/permissions/grant", w.Tok(t, "owner2"), ports.RolePermissionRequest{Permission: p.Crm.Leads.Read}); r.Status != http.StatusOK {
		t.Fatalf("the platform operator grants on a custom role an owner holds: %d %s, want 200", r.Status, r.Body)
	}
	// The owner and an administrator who hold the role are the company caller: the gate refuses.
	w.F.AssignRole(t, w.Owner.AccessToken, w.Mid(t, "admin"), custom)
	w.Relogin(t, "admin")
	w.Relogin(t, "owner2") // the operator's edit rotated every holder's stamp
	for who, tok := range map[string]string{"owner": w.Tok(t, "owner2"), "administrator": w.Tok(t, "admin")} {
		r := w.F.DoWithHeaders(t, http.MethodPost, "/api/v1/roles/"+custom+"/permissions/grant", tok, ports.RolePermissionRequest{Permission: p.Crm.Leads.ReadAll}, nil)
		if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != "forbidden" {
			t.Fatalf("a company %s who holds the role grants on it: %d %s, want 403 forbidden (the route gate)", who, r.Status, r.Body)
		}
	}
}
