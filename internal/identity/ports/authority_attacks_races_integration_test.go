//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goal 9: break an invariant by racing. Every race runs
// raceRounds rounds of REAL concurrent HTTP against the real mux and database;
// after every round the tenant-wide invariants are checked, plus the invariant
// the race is about. A race never asserts WHO wins, only what must hold whoever
// does.

package ports_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestAttack_Races_OwnersRemovingEachOtherAcrossCommands: owner A deactivates owner
// B while B revokes A's Company Owner role (the crossed commands; the same-command
// races are in membership_concurrency_safety_test.go). At most one removal wins, the
// tenant keeps an active owner, and the survivors repair the loser for the next round.
func TestAttack_Races_OwnersRemovingEachOtherAcrossCommands(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	ownerRole := w.Roles[role.SystemRoles.Tenant.CompanyOwner]
	a, b := w.Owner.MembershipID, w.Mid(t, "owner2")
	for round := range hosttest.RaceRounds {
		aTok, bTok := w.Owner.AccessToken, w.Tok(t, "owner2")
		res := w.RaceOnce(t,
			w.Call(http.MethodPost, "/api/v1/users/"+b+"/departures", aTok, ports.MarkUserLeftRequest{Reason: "owner race"}),
			w.Call(http.MethodDelete, "/api/v1/users/"+a+"/roles/"+ownerRole, bTok, nil))
		for _, r := range res {
			hosttest.OnlyStatuses(t, "crossed owner removal", r, http.StatusOK, http.StatusForbidden, http.StatusConflict, http.StatusUnauthorized)
		}
		if res[0].Status == http.StatusOK && res[1].Status == http.StatusOK {
			t.Fatalf("round %d: both removals succeeded", round)
		}
		w.CheckInvariants(t, "owners round")
		// repair: whoever is still a healthy owner puts the other back
		ua := w.F.GetUser(t, w.Tok(t, "office"), a) // the list is active-only; a deactivated owner is read by id
		ub := w.F.GetUser(t, w.Tok(t, "office"), b)
		healthy := func(u ports.UserDto) bool { return u.Status == "active" && slices.Contains(u.RoleIDs, ownerRole) }
		switch {
		case healthy(ua) && healthy(ub):
		case healthy(ua):
			w.Relogin(t, "owner")
			w.RepairOwner(t, w.Owner.AccessToken, "owner2", ub, ownerRole)
			w.Relogin(t, "owner2")
		case healthy(ub):
			w.Relogin(t, "owner2")
			w.RepairOwner(t, w.Tok(t, "owner2"), "owner", ua, ownerRole)
			w.Relogin(t, "owner")
		default:
			t.Fatalf("round %d: no healthy owner left", round)
		}
	}
}

// TestAttack_Races_ProfileEditCannotUndoAnAuthorityCommand: an Administrator edits
// a member's profile while the owner changes that member's roles, overrides,
// status or manager. The profile edit writes whole-aggregate; it must not write a
// stale role set, status, override list or manager link back over a committed command.
func TestAttack_Races_ProfileEditCannotUndoAnAuthorityCommand(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	ownTok, admTok := w.Owner.AccessToken, w.Tok(t, "admin")
	tgt := f.CreateMember(t, w.Owner, "profilerace")
	execRole, leadRole := w.Roles[role.SystemRoles.Tenant.SalesExecutive], w.Roles[role.SystemRoles.Tenant.TeamLead]
	f.AssignRole(t, ownTok, tgt.MembershipID, execRole)
	base := "/api/v1/users/" + tgt.MembershipID
	type command struct {
		name    string
		do      hosttest.ReqFn
		undo    func()
		applied func(u ports.UserDto, ov string) bool
	}
	cmds := []command{
		{"deactivate", w.Call(http.MethodPost, base+"/departures", ownTok, ports.MarkUserLeftRequest{Reason: "profile race"}),
			// a reactivation spends the acting person's reset budget: a fresh operator undoes each round
			func() { f.StaffReactivate(t, w.Owner.TenantID, tgt.MembershipID) },
			func(u ports.UserDto, _ string) bool { return u.Status == "left" }},
		{"revoke the role", w.Call(http.MethodDelete, base+"/roles/"+execRole, ownTok, nil),
			func() { f.AssignRole(t, ownTok, tgt.MembershipID, execRole) },
			func(u ports.UserDto, _ string) bool { return !slices.Contains(u.RoleIDs, execRole) }},
		{"assign another role", w.Call(http.MethodPost, base+"/roles", ownTok, ports.AssignUserRoleRequest{RoleID: leadRole}),
			func() { f.AuthedJSON(t, http.MethodDelete, base+"/roles/"+leadRole, ownTok, nil) },
			func(u ports.UserDto, _ string) bool { return slices.Contains(u.RoleIDs, leadRole) }},
		{"replace overrides", w.Call(http.MethodPatch, base+"/permission-overrides", ownTok, ports.ReplaceUserPermissionOverridesRequest{Granted: []string{p.Crm.Leads.Read}, Revoked: []string{}}),
			func() { f.GrantOverrides(t, ownTok, tgt.MembershipID, []string{}, nil) },
			func(_ ports.UserDto, ov string) bool { return strings.Contains(ov, p.Crm.Leads.Read) }},
		{"set the manager", w.Call(http.MethodPut, base+"/manager", ownTok, ports.AssignUserManagerRequest{ManagerID: w.Mid(t, "sales")}),
			func() { f.AuthedJSON(t, http.MethodDelete, base+"/manager", ownTok, nil) },
			func(u ports.UserDto, _ string) bool { return u.ReportsTo == w.Mid(t, "sales") }},
	}
	for _, c := range cmds {
		// arch-test:serial — the commands share one world and one target; each runs its rounds to completion first.
		t.Run(c.name, func(t *testing.T) {
			for round := range hosttest.RaceRounds {
				edit := w.Call(http.MethodPatch, base+"/profile", admTok, ports.UpdateUserProfileRequest{Designation: "round " + string(rune('a'+round)), Department: "race"})
				res := w.RaceOnce(t, c.do, edit)
				hosttest.OnlyStatuses(t, c.name, res[0], http.StatusOK)
				hosttest.OnlyStatuses(t, "profile edit", res[1], http.StatusOK, http.StatusConflict, http.StatusForbidden)
				got := f.GetUser(t, ownTok, tgt.MembershipID)
				if res[0].Status == http.StatusOK && !c.applied(got, w.OverridesOf(t, w.Owner.TenantID, tgt.MembershipID)) {
					t.Fatalf("round %d: %s answered 204 but the profile edit wrote the old state back: %+v", round, c.name, got)
				}
				w.CheckInvariants(t, c.name)
				c.undo()
				if u := f.GetUser(t, ownTok, tgt.MembershipID); u.Status != "active" || !slices.Contains(u.RoleIDs, execRole) || len(u.RoleIDs) != 1 || u.ReportsTo != "" {
					t.Fatalf("round %d: the undo of %s left %+v", round, c.name, u)
				}
			}
		})
	}
}
