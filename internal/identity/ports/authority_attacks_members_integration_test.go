//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goal 5 (and the membership half of goals 1, 2 and 3): act on a
// peer, a senior or oneself. Every persona is pointed at every member of the
// tenant it does not strictly outrank, through every membership command. The
// whole matrix must be refused AND leave the world exactly as it was.

package ports_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// atkTargets are the members a persona is pointed at. "gone" is deactivated.
var atkTargets = []string{"owner", "owner2", "admin", "office", "adminRO", "senior", "sales", "hr", "lead", "custom", "exec", "exec2", "norole", "gone"}

// atkActors are the personas that attack. The registered owner is not one: an
// owner may act on another owner, so there is nothing to refuse.
var atkActors = []string{"owner2", "admin", "office", "adminRO", "senior", "sales", "hr", "lead", "custom", "exec", "exec2", "norole"}

// TestAttack_Members_NobodyActsOnAPeerASeniorOrThemselves is goal 5 across
// every persona and every membership command.
func TestAttack_Members_NobodyActsOnAPeerASeniorOrThemselves(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	execRole := w.Roles[role.SystemRoles.Tenant.SalesExecutive]
	var rows []hosttest.Attack
	for _, actor := range atkActors {
		for _, target := range atkTargets {
			selfTarget := target == actor
			// An actor strictly outranking the target may act; those pairs are not attacks.
			if !selfTarget && w.Rank(actor) < w.TargetRank(target) {
				continue
			}
			// The owner role is not an owner pair for owner2: the registered owner is another owner.
			if actor == "owner2" && target != "owner2" {
				continue
			}
			id := w.TargetID(t, target)
			status, code := http.StatusForbidden, "insufficient_rank"
			switch {
			case actor == "adminRO":
				code = "" // the route gate answers first: the read-bundle Administrator holds none of the write permissions
			case selfTarget:
				code = "self_modification_forbidden"
			}
			base := "/api/v1/users/" + id
			add := func(what, method, path string, body any) {
				rows = append(rows, hosttest.Attack{Who: actor, What: what + " -> " + target, Method: method, Path: path, Body: body, Status: status, Code: code})
			}
			add("assign role", http.MethodPost, base+"/roles", ports.AssignUserRoleRequest{RoleID: execRole})
			add("revoke role", http.MethodDelete, base+"/roles/"+execRole, nil)
			add("replace overrides", http.MethodPatch, base+"/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}})
			add("deactivate", http.MethodPost, base+"/departures", ports.MarkUserLeftRequest{Reason: "attack"})
			// a reactivation is decided like a reset (re-review 2 RR2-C1): below the Administrator
			// tier the tier answers first, and an owner's reactivation is LeadKart staff's
			reactivate := hosttest.Attack{Who: actor, What: "reactivate -> " + target, Method: http.MethodPost, Path: base + "/reactivate", Status: status, Code: code}
			switch {
			case actor == "adminRO":
			case w.Rank(actor) > 10: // below the Administrator tier (owner2, admin, office)
				reactivate.Code = "admin_tier_required"
			case !selfTarget && w.TargetRank(target) == 0:
				reactivate.Code = "staff_authority_required"
			}
			rows = append(rows, reactivate)
			mgr := w.Mid(t, actor) // self-appointment: the actor makes themselves the target's manager
			if selfTarget {
				mgr = w.Mid(t, "owner") // appointing oneself manager of oneself is a different (422) rule
			}
			add("set manager", http.MethodPut, base+"/manager", ports.AssignUserManagerRequest{ManagerID: mgr})
			add("clear manager", http.MethodDelete, base+"/manager", nil)
			if !selfTarget { // editing your own profile is allowed
				add("edit profile", http.MethodPatch, base+"/profile", ports.UpdateUserProfileRequest{Designation: "pwned"})
			}
		}
	}
	w.AssertGrouped(t, rows)
}

// TestAttack_Members_RoleConferralTables is goals 1 and 3 for role assignment:
// each persona is offered every role above or at its own level for a JUNIOR
// target it may otherwise act on (the colluder / a role-less member), and for
// itself nothing changes.
func TestAttack_Members_RoleConferralTables(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	rr := role.SystemRoles.Tenant
	// level of each seeded role, as seeded
	levels := map[string]int{rr.CompanyOwner: 0, rr.Administrator: 10, rr.OfficeAdministrator: 10, rr.SeniorManager: 15, rr.SalesManager: 20, rr.HrManager: 20, rr.TeamLead: 30, rr.SalesExecutive: 50, hosttest.CustomRoleName: 40}
	var rows []hosttest.Attack
	for _, actor := range []string{"admin", "office", "senior", "sales", "hr", "lead", "custom"} {
		for roleName, lvl := range levels {
			if lvl > w.Rank(actor) {
				continue // strictly below the actor: that is a legitimate assignment
			}
			// norole (rank 99) is junior to every actor: the target is fine, the ROLE is the attack.
			code := "insufficient_rank"
			rows = append(rows, hosttest.Attack{Who: actor, What: "confer " + roleName + " on norole", Method: http.MethodPost,
				Path: "/api/v1/users/" + w.Mid(t, "norole") + "/roles", Body: ports.AssignUserRoleRequest{RoleID: w.Roles[roleName]},
				Status: http.StatusForbidden, Code: code})
			rows = append(rows, hosttest.Attack{Who: actor, What: "confer " + roleName + " on exec2", Method: http.MethodPost,
				Path: "/api/v1/users/" + w.Mid(t, "exec2") + "/roles", Body: ports.AssignUserRoleRequest{RoleID: w.Roles[roleName]},
				Status: http.StatusForbidden, Code: code})
		}
	}
	w.AssertGrouped(t, slices.Clone(rows))
}

// TestAttack_Members_ManagerLinksCannotLoopOrInvert is goal 5 for the reporting
// chain, with an actor who is entitled to act (the owner): the link itself must
// still be refused when it would close a loop, put a junior or a peer over a
// member, name an inactive or foreign member, or point at the member itself.
func TestAttack_Members_ManagerLinksCannotLoopOrInvert(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	// chain: exec -> lead -> sales -> senior -> admin ; exec2 -> lead ; hr -> senior
	put := func(what, member, manager string, status int, code string) hosttest.Attack {
		return hosttest.Attack{Who: "owner", What: what, Method: http.MethodPut, Path: "/api/v1/users/" + member + "/manager",
			Body: ports.AssignUserManagerRequest{ManagerID: manager}, Status: status, Code: code}
	}
	m := func(key string) string { return w.Mid(t, key) }
	w.AssertRows(t, []hosttest.Attack{
		put("close the loop: the top of the chain reports to the bottom", m("admin"), m("exec"), http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("close a loop one step up", m("senior"), m("lead"), http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("a junior over a senior", m("senior"), m("exec2"), http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("a peer over a peer (managers)", m("sales"), m("hr"), http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("a peer over a peer (executives)", m("exec"), m("exec2"), http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("an unroled member over an executive", m("exec"), m("norole"), http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("a member who left as the manager", m("lead"), w.GoneOwner.MembershipID, http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("another tenant's member as the manager", m("lead"), w.VExec.MembershipID, http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("a member that does not exist as the manager", m("lead"), "01a1f6e5-0000-7000-8000-000000000001", http.StatusUnprocessableEntity, "manager_not_eligible"),
		put("a member as their own manager", m("lead"), m("lead"), http.StatusUnprocessableEntity, "user_invalid"),
		// Administrator over the Senior Manager is the one valid direction; the tenant's owners have no manager
		put("an executive over an owner", m("owner2"), m("exec"), http.StatusUnprocessableEntity, "manager_not_eligible"),
	})
}
