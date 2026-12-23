//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureWith → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — the cascade crosses the real forwarder, router and
// Postgres; a virtual clock cannot order them.

// Attack suite, goal 7: keep using a token after the facts behind it changed. On
// the production stack (stamp cascade wired) every kind of authority change must
// end the affected member's old token on the very next request, whether the
// token was used (cache warm) or never used (cache cold), on an authority command,
// an identity read and another module's route alike.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestAttack_Stale_EveryAuthorityChangeEndsTheOldToken is goal 7.
func TestAttack_Stale_EveryAuthorityChangeEndsTheOldToken(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorldWith(t, true)
	f := w.F
	p := permission.IdentityPermissions
	salesMgr := w.Roles[role.SystemRoles.Tenant.SalesManager]
	execRole := w.Roles[role.SystemRoles.Tenant.SalesExecutive]
	jr := f.CreateMember(t, w.Owner, "stalejr") // a junior whose overrides are already empty: replacing them with nothing is a no-op
	f.AssignRole(t, w.Owner.AccessToken, jr.MembershipID, execRole)

	type change struct {
		name   string
		roleID func(t *testing.T) string // the role the member is spawned with
		apply  func(t *testing.T, m hosttest.CreatedMember, ownRole string)
	}
	ownerTok := w.Owner.AccessToken
	customWithInventory := func(t *testing.T) string {
		id := f.CustomRole(t, ownerTok, "Stale Role "+ids.NewV7().String()[24:], 40)
		if r := f.GrantRolePerm(t, ownerTok, id, p.Inventory.Catalog.Read); r.Status != http.StatusOK {
			t.Fatalf("grant inventory.catalog.read: %d %s", r.Status, r.Body)
		}
		return id
	}
	sales := func(*testing.T) string { return salesMgr }
	changes := []change{
		{"a role is revoked", sales, func(t *testing.T, m hosttest.CreatedMember, _ string) {
			if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+m.MembershipID+"/roles/"+salesMgr, ownerTok, nil); r.Status != http.StatusOK {
				t.Fatalf("revoke: %d %s", r.Status, r.Body)
			}
		}},
		{"a role is added", sales, func(t *testing.T, m hosttest.CreatedMember, _ string) {
			f.AssignRole(t, ownerTok, m.MembershipID, w.Roles[role.SystemRoles.Tenant.Administrator])
		}},
		{"an override is added", sales, func(t *testing.T, m hosttest.CreatedMember, _ string) {
			f.GrantOverrides(t, ownerTok, m.MembershipID, append(hosttest.AtkRoutePerms(), p.Crm.Leads.Assign), nil)
		}},
		{"an override is removed", sales, func(t *testing.T, m hosttest.CreatedMember, _ string) {
			f.GrantOverrides(t, ownerTok, m.MembershipID, []string{}, nil)
		}},
		{"the role loses a permission", customWithInventory, func(t *testing.T, _ hosttest.CreatedMember, ownRole string) {
			if r := f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+ownRole+"/permissions/revoke", ownerTok, ports.RolePermissionRequest{Permission: p.Inventory.Catalog.Read}); r.Status != http.StatusOK {
				t.Fatalf("revoke role permission: %d %s", r.Status, r.Body)
			}
		}},
		{"the role is re-levelled", customWithInventory, func(t *testing.T, _ hosttest.CreatedMember, ownRole string) {
			lvl := 45
			if r := f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+ownRole, ownerTok, ports.UpdateRoleRequest{HierarchyLevel: &lvl}); r.Status != http.StatusOK {
				t.Fatalf("re-level: %d %s", r.Status, r.Body)
			}
		}},
		{"the member is deactivated", sales, func(t *testing.T, m hosttest.CreatedMember, _ string) {
			if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", ownerTok, ports.MarkUserLeftRequest{Reason: "stale attack"}); r.Status != http.StatusOK {
				t.Fatalf("deactivate: %d %s", r.Status, r.Body)
			}
		}},
	}
	probes := []struct {
		what, method, path string
		body               any
		okStatus           int
	}{
		{"an authority command", http.MethodPatch, "/api/v1/users/" + jr.MembershipID + "/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}, http.StatusOK},
		{"an identity read", http.MethodGet, "/api/v1/users?page_size=5", nil, http.StatusOK},
		{"another module's route", http.MethodGet, "/api/v1/inventory/products", nil, http.StatusOK},
	}
	for _, c := range changes {
		for _, warm := range []bool{true, false} {
			state := "cache cold"
			if warm {
				state = "cache warm"
			}
			// arch-test:serial — the cases share one world and one cascade; each needs the previous one's events delivered.
			t.Run(c.name+" / "+state, func(t *testing.T) {
				ownRole := c.roleID(t)
				m, tok := w.Spawn(t, "stale", ownRole)
				if warm {
					for _, pr := range probes { // the probes would succeed: the stamp cache now holds the member's stamp
						if r := f.AuthedJSON(t, pr.method, pr.path, tok, pr.body); r.Status != pr.okStatus {
							t.Fatalf("sanity: %s before the change: %d %s, want %d", pr.what, r.Status, r.Body, pr.okStatus)
						}
					}
				}
				c.apply(t, m, ownRole)
				if warm {
					if s := f.UntilStale(t, tok); s.Status != http.StatusUnauthorized {
						t.Fatalf("the old token after %s: %d %s, want 401", c.name, s.Status, s.Body)
					}
				}
				for _, pr := range probes {
					r := f.AuthedJSON(t, pr.method, pr.path, tok, pr.body)
					if r.Status != http.StatusUnauthorized {
						t.Errorf("%s with the old token after %s (%s): %d %s, want 401", pr.what, c.name, state, r.Status, r.Body)
					}
				}
			})
		}
	}
}
