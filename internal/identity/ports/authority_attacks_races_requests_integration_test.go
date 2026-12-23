//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goal 9, continued: approvals against everything that can change
// under them, roles against their holders, and persons against their memberships.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestAttack_Races_ApprovalsAreAtomicAndBounded: (1) two Administrators approve ONE
// request: exactly one wins, the grant lands once; (2) an approval races the
// requester's deactivation: the grant exists exactly when the request is approved;
// (3) an approval races the approver losing the permission it needs: same.
func TestAttack_Races_ApprovalsAreAtomicAndBounded(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	x := p.Inventory.Catalog.Manage
	exec2 := w.Mid(t, "exec2")
	grantCount := func() int {
		return strings.Count(w.OverridesOf(t, w.Owner.TenantID, exec2), x+"@")
	}

	// arch-test:serial — the three races share one world and one requester; each runs its rounds to completion first.
	t.Run("two approvers, one request", func(t *testing.T) {
		for round := range hosttest.RaceRounds {
			w.Relogin(t, "exec2")
			id := w.SubmitFor(t, "exec2", x)
			path := "/api/v1/permission-requests/" + id + "/approve"
			body := ports.ApprovePermissionRequestRequest{DecisionReason: "race"}
			res := w.RaceOnce(t, w.Call(http.MethodPost, path, w.Tok(t, "admin"), body), w.Call(http.MethodPost, path, w.Tok(t, "office"), body))
			wins := 0
			for _, r := range res {
				hosttest.OnlyStatuses(t, "approve", r, http.StatusOK, http.StatusConflict, http.StatusNotFound)
				if r.Status == http.StatusOK {
					wins++
				}
			}
			if wins != 1 || w.RequestState(t, id) != "approved" || grantCount() != 1 {
				t.Fatalf("round %d: %d approvals won, request %s, grant landed %d times (statuses %d, %d)", round, wins, w.RequestState(t, id), grantCount(), res[0].Status, res[1].Status)
			}
			w.CheckInvariants(t, "two approvers")
			w.ResetGrants(t, "exec2")
		}
	})

	// arch-test:serial — see above.
	t.Run("approve vs the requester's deactivation", func(t *testing.T) {
		for round := range hosttest.RaceRounds {
			w.Relogin(t, "exec2")
			id := w.SubmitFor(t, "exec2", x)
			res := w.RaceOnce(t,
				w.Call(http.MethodPost, "/api/v1/permission-requests/"+id+"/approve", w.Tok(t, "admin"), ports.ApprovePermissionRequestRequest{DecisionReason: "race"}),
				w.Call(http.MethodPost, "/api/v1/users/"+exec2+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "race"}))
			hosttest.OnlyStatuses(t, "approve", res[0], http.StatusOK, http.StatusConflict)
			hosttest.OnlyStatuses(t, "deactivate", res[1], http.StatusOK)
			approved := w.RequestState(t, id) == "approved"
			if approved != (res[0].Status == http.StatusOK) || approved != (grantCount() == 1) {
				t.Fatalf("round %d: approve answered %d, request approved=%v, grant landed %d times: a grant must exist exactly when the approval did", round, res[0].Status, approved, grantCount())
			}
			w.DenyIfPending(t, id)
			// a reactivation issues a fresh temporary password (and spends the acting person's reset
			// budget, so a fresh operator brings exec2 back each round): the next relogin uses it
			w.Who["exec2"].Password = w.F.StaffReactivate(t, w.Owner.TenantID, exec2)
			w.ResetGrants(t, "exec2")
			w.CheckInvariants(t, "approve vs deactivate")
		}
	})

	// arch-test:serial — see above.
	t.Run("approve vs the approver losing the permission", func(t *testing.T) {
		for round := range hosttest.RaceRounds {
			w.ResetGrants(t, "lead", x) // the Team Lead holds x by override, so she may approve it for her report
			w.Relogin(t, "lead")
			w.Relogin(t, "exec2")
			id := w.SubmitFor(t, "exec2", x)
			res := w.RaceOnce(t,
				w.Call(http.MethodPost, "/api/v1/permission-requests/"+id+"/approve", w.Tok(t, "lead"), ports.ApprovePermissionRequestRequest{DecisionReason: "race"}),
				w.Call(http.MethodPatch, "/api/v1/users/"+w.Mid(t, "lead")+"/permission-overrides", w.Owner.AccessToken, ports.ReplaceUserPermissionOverridesRequest{Granted: hosttest.AtkRoutePerms(), Revoked: []string{}}))
			hosttest.OnlyStatuses(t, "approve", res[0], http.StatusOK, http.StatusForbidden, http.StatusUnauthorized, http.StatusNotFound)
			hosttest.OnlyStatuses(t, "revoke", res[1], http.StatusOK)
			approved := w.RequestState(t, id) == "approved"
			if approved != (res[0].Status == http.StatusOK) || approved != (grantCount() == 1) {
				t.Fatalf("round %d: approve answered %d, request approved=%v, grant landed %d times", round, res[0].Status, approved, grantCount())
			}
			w.DenyIfPending(t, id)
			w.ResetGrants(t, "exec2")
			w.CheckInvariants(t, "approve vs approver loses permission")
		}
	})
}

// TestAttack_Races_RolesAgainstTheirHoldersAndLinks: (1) deleting a role races
// assigning it; (2) a permission edit races an assignment by a member who may
// assign the role only as it was; (3) a re-level races a manager change of a holder.
func TestAttack_Races_RolesAgainstTheirHoldersAndLinks(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	ownTok := w.Owner.AccessToken
	norole := w.Mid(t, "norole")

	// arch-test:serial — the races share one world; each runs its rounds to completion first.
	t.Run("deactivate a role vs assign it", func(t *testing.T) {
		for round := range hosttest.RaceRounds {
			id := f.CustomRole(t, ownTok, "Delete Race "+string(rune('a'+round)), 60)
			res := w.RaceOnce(t,
				w.CallRoleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/deactivate", ownTok, nil),
				w.Call(http.MethodPost, "/api/v1/users/"+norole+"/roles", w.Tok(t, "admin"), ports.AssignUserRoleRequest{RoleID: id}))
			hosttest.OnlyStatuses(t, "deactivate", res[0], http.StatusOK, http.StatusConflict)
			hosttest.OnlyStatuses(t, "assign", res[1], http.StatusOK, http.StatusNotFound, http.StatusConflict)
			if res[0].Status == http.StatusOK && res[1].Status == http.StatusOK {
				t.Errorf("round %d: the role was deactivated AND assigned", round)
			}
			w.CheckInvariants(t, "deactivate vs assign") // no active member may hold an inactive role
			if u := f.GetUser(t, ownTok, norole); slices.Contains(u.RoleIDs, id) {
				if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+norole+"/roles/"+id, ownTok, nil); r.Status != http.StatusOK {
					t.Fatalf("round %d: clean up the holder: %d %s", round, r.Status, r.Body)
				}
			}
		}
	})

	// arch-test:serial — see above.
	t.Run("edit a role's permissions vs assign it", func(t *testing.T) {
		id := f.CustomRole(t, ownTok, "Perm Race", 60)
		if r := f.GrantRolePerm(t, ownTok, id, p.Tasks.WorkItems.Reassign); r.Status != http.StatusOK {
			t.Fatalf("seed role permission: %d %s", r.Status, r.Body)
		}
		extra := p.Inventory.Catalog.Manage // "sales" may confer the role as it stands, not with this
		for round := range hosttest.RaceRounds {
			res := w.RaceOnce(t,
				w.Call(http.MethodPost, "/api/v1/users/"+norole+"/roles", w.Tok(t, "sales"), ports.AssignUserRoleRequest{RoleID: id}),
				w.CallRoleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/grant", ownTok, ports.RolePermissionRequest{Permission: extra}))
			hosttest.OnlyStatuses(t, "assign", res[0], http.StatusOK, http.StatusForbidden)
			hosttest.OnlyStatuses(t, "grant", res[1], http.StatusOK, http.StatusForbidden)
			u := f.GetUser(t, ownTok, norole)
			holds := slices.Contains(u.RoleIDs, id)
			if holds != (res[0].Status == http.StatusOK) {
				t.Fatalf("round %d: assign answered %d but the member holds the role=%v", round, res[0].Status, holds)
			}
			w.CheckInvariants(t, "perm edit vs assign")
			if holds {
				if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+norole+"/roles/"+id, ownTok, nil); r.Status != http.StatusOK {
					t.Fatalf("round %d: clean up the holder: %d %s", round, r.Status, r.Body)
				}
			}
			if r := f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+id+"/permissions/revoke", ownTok, ports.RolePermissionRequest{Permission: extra}); r.Status != http.StatusOK {
				t.Fatalf("round %d: take the permission off again: %d %s", round, r.Status, r.Body)
			}
		}
	})

	// arch-test:serial — see above.
	t.Run("re-level a role vs change its holder's manager", func(t *testing.T) {
		lvl40 := f.CustomRole(t, ownTok, "Level Race", 40)
		h := f.CreateMember(t, w.Owner, "levelrace")
		f.AssignRole(t, ownTok, h.MembershipID, lvl40)
		f.SetManager(t, ownTok, h.MembershipID, w.Mid(t, "lead")) // lead rank 30
		for round := range hosttest.RaceRounds {
			to25 := 25 // more senior than the Team Lead (30) the holder reports to
			res := w.RaceOnce(t,
				w.CallRoleWrite(t, http.MethodPatch, "/api/v1/roles/"+lvl40, ownTok, ports.UpdateRoleRequest{HierarchyLevel: &to25}),
				w.Call(http.MethodPut, "/api/v1/users/"+h.MembershipID+"/manager", ownTok, ports.AssignUserManagerRequest{ManagerID: w.Mid(t, "sales")}))
			hosttest.OnlyStatuses(t, "re-level", res[0], http.StatusOK, http.StatusUnprocessableEntity)
			hosttest.OnlyStatuses(t, "manager", res[1], http.StatusOK)
			w.CheckInvariants(t, "re-level vs manager") // every manager strictly senior to the report
			back := 40
			if r := f.RoleWrite(t, http.MethodPatch, "/api/v1/roles/"+lvl40, ownTok, ports.UpdateRoleRequest{HierarchyLevel: &back}); r.Status != http.StatusOK {
				t.Fatalf("round %d: re-level back: %d %s", round, r.Status, r.Body)
			}
			f.SetManager(t, ownTok, h.MembershipID, w.Mid(t, "lead"))
		}
	})
}

// TestAttack_Races_PersonsAgainstTheirMemberships: (1) one person, left in two
// tenants, is reactivated in both at once: both end active (ADR 0079), each answer issues
// its company's login a temporary password (a login per company), and no deadlock
// victim surfaces as a 500; (2) a global suspension races reactivating the other owner of the only owner's
// tenant: the tenant never ends without an active owner who can act.
func TestAttack_Races_PersonsAgainstTheirMemberships(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	op := f.MintPlatformTokenWith(t, []string{p.Platform.RolesView}, false)
	personOf := func(id string) ports.PersonDto {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/persons/"+id, op, nil)
		var d ports.PersonDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
			t.Fatalf("read person %s: %d %s", id, r.Status, r.Body)
		}
		return d
	}
	execRole := w.Roles[role.SystemRoles.Tenant.SalesExecutive]

	// arch-test:serial — the races share one world; each runs its rounds to completion first.
	t.Run("two reactivations of one person in two tenants", func(t *testing.T) {
		m := f.CreateMember(t, w.Owner, "twotenants")
		f.AssignRole(t, w.Owner.AccessToken, m.MembershipID, execRole)
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "setup"}); r.Status != http.StatusOK {
			t.Fatalf("deactivate in T: %d %s", r.Status, r.Body)
		}
		vr := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", w.Victim.AccessToken, ports.CreateUserRequest{Email: m.Email, Password: m.Password, FirstName: "Two", LastName: "Tenants"})
		var cu ports.CreateUserResponse
		if vr.Status != http.StatusCreated || json.Unmarshal(vr.Body, &cu) != nil {
			t.Fatalf("attach the person to V: %d %s", vr.Status, vr.Body)
		}
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+cu.MembershipID+"/departures", w.Victim.AccessToken, ports.MarkUserLeftRequest{Reason: "setup"}); r.Status != http.StatusOK {
			t.Fatalf("deactivate in V: %d %s", r.Status, r.Body)
		}
		for round := range hosttest.RaceRounds {
			res := w.RaceOnce(t, w.StaffReactivates(t, w.Owner.TenantID, m.MembershipID), w.StaffReactivates(t, w.Victim.TenantID, cu.MembershipID))
			issued := 0
			for _, r := range res {
				// ADR 0079 amendment: a login is (company, email); each reactivation issues its own
				// company's login a temporary password, whatever the other one does.
				hosttest.OnlyStatuses(t, "reactivate", r, http.StatusCreated)
				if got := hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body); got.TemporaryPassword != "" {
					issued++
				}
			}
			if issued != 2 {
				t.Fatalf("round %d: %d reactivations issued a temporary password, want both", round, issued)
			}
			active := 0
			if u := f.GetUser(t, w.Owner.AccessToken, m.MembershipID); u.Status == "active" {
				active++
			}
			if u := f.GetUser(t, w.Victim.AccessToken, cu.MembershipID); u.Status == "active" {
				active++
			}
			if active != 2 {
				t.Fatalf("round %d: the person has %d active memberships after two reactivations, want both", round, active)
			}
			// back to inactive in both
			f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "round over"})
			f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+cu.MembershipID+"/departures", w.Victim.AccessToken, ports.MarkUserLeftRequest{Reason: "round over"})
		}
	})

	for _, kind := range []string{"global suspension"} {
		// arch-test:serial — see above.
		t.Run(kind+" vs reactivating the other owner", func(t *testing.T) {
			var zOwner hosttest.RegisteredTenant
			var q hosttest.CreatedMember
			ownerRoleOf := func(z hosttest.RegisteredTenant) string {
				return f.RoleIDByName(t, z.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
			}
			fresh := func(round int) {
				zOwner = f.RegisterAndLogin(t, "pz"+string(rune('a'+round%26)))
				q = f.CreateMember(t, zOwner, "pzq")
				f.AssignRole(t, zOwner.AccessToken, q.MembershipID, ownerRoleOf(zOwner))
				if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+q.MembershipID+"/departures", zOwner.AccessToken, ports.MarkUserLeftRequest{Reason: "setup"}); r.Status != http.StatusOK {
					t.Fatalf("deactivate the second owner: %d %s", r.Status, r.Body)
				}
			}
			fresh(0)
			for round := range hosttest.RaceRounds {
				verb := "/global-suspend"
				var body any = ports.GlobalSuspendPersonRequest{Reason: "race"}
				// an owner's reactivation is LeadKart staff's (re-review 2 RR2-C1): a fresh operator races
				res := w.RaceOnce(t,
					w.Call(http.MethodPost, "/api/v1/platform/persons/"+zOwner.PersonID+verb, op, body),
					w.StaffReactivates(t, zOwner.TenantID, q.MembershipID))
				hosttest.OnlyStatuses(t, kind, res[0], http.StatusOK, http.StatusConflict)
				hosttest.OnlyStatuses(t, "reactivate", res[1], http.StatusCreated, http.StatusConflict)
				// the tenant must keep an active owner whose person can still act
				users := w.ListUsersAs(t, op, zOwner.TenantID)
				ownerRole := ownerRoleOf2(w, zOwner.TenantID, op, t)
				ok := false
				for _, u := range users {
					if u.Status == "active" && slices.Contains(u.RoleIDs, ownerRole) {
						if d := personOf(u.PersonID); d.IsActive && !d.IsGloballySuspended {
							ok = true
						}
					}
				}
				if !ok {
					t.Fatalf("round %d: after a %s racing a reactivation (statuses %d, %d) the tenant has no active owner who can act", round, kind, res[0].Status, res[1].Status)
				}
				if kind == "global suspension" {
					if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+zOwner.PersonID+"/lift-global-suspension", op, nil); r.Status != http.StatusOK {
						t.Fatalf("round %d: lift the suspension: %d %s", round, r.Status, r.Body)
					}
					f.EvictStamp(t, zOwner.PersonID)
					zOwner.AccessToken = f.LoginToken(t, zOwner.Email, zOwner.Password)
					if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+q.MembershipID+"/departures", zOwner.AccessToken, ports.MarkUserLeftRequest{Reason: "round over"}); r.Status != http.StatusOK && r.Status != http.StatusConflict {
						t.Fatalf("round %d: deactivate the second owner again: %d %s", round, r.Status, r.Body)
					}
				}
			}
		})
	}
}

// ownerRoleOf2 resolves the Company Owner role id of a tenant as a scoped operator.
func ownerRoleOf2(w *hosttest.AttackWorld, tenantID, opTok string, t *testing.T) string {
	t.Helper()
	r := w.F.DoWithHeaders(t, http.MethodGet, "/api/v1/roles", opTok, nil, hosttest.ScopeHdr(tenantID))
	var lr ports.ListRolesResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &lr) != nil {
		t.Fatalf("operator lists roles of %s: %d %s", tenantID, r.Status, r.Body)
	}
	for _, rd := range lr.Roles {
		if rd.Name == role.SystemRoles.Tenant.CompanyOwner {
			return rd.ID
		}
	}
	t.Fatalf("no Company Owner role in %s", tenantID)
	return ""
}

// TestAttack_Persons_ReactivatingWhileActiveElsewhereLeavesTheOtherLogin: reactivating a
// membership of a person who is active in another tenant issues this company's login a
// temporary password (ADR 0079 amendment, 2026-12-09: a login is (company, email)); the other
// company's login is untouched, and each temporary password signs in to its own company only.
func TestAttack_Persons_ReactivatingWhileActiveElsewhereLeavesTheOtherLogin(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	m := f.CreateMember(t, w.Owner, "twotenants")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "setup"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate in T: %d %s", r.Status, r.Body)
	}
	vr := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", w.Victim.AccessToken, ports.CreateUserRequest{Email: m.Email, Password: m.Password, FirstName: "Two", LastName: "Tenants"})
	var cu ports.CreateUserResponse
	if vr.Status != http.StatusCreated || json.Unmarshal(vr.Body, &cu) != nil {
		t.Fatalf("attach the person to V: %d %s", vr.Status, vr.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+cu.MembershipID+"/departures", w.Victim.AccessToken, ports.MarkUserLeftRequest{Reason: "setup"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate in V: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/reactivate", w.Owner.AccessToken, nil)
	f.WantStatus(t, "reactivate in T", r, http.StatusCreated)
	inT := hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body)
	if inT.TemporaryPassword == "" {
		t.Fatal("reactivate in T: no temporary password")
	}
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+cu.MembershipID+"/reactivate", w.Victim.AccessToken, nil)
	f.WantStatus(t, "reactivate in V while active in T", r, http.StatusCreated)
	inV := hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body)
	if inV.TemporaryPassword == "" {
		t.Fatal("reactivate in V while active in T: no temporary password")
	}
	if u := f.GetUser(t, w.Victim.AccessToken, cu.MembershipID); u.Status != "active" {
		t.Errorf("V's membership after the reactivation: %q, want active", u.Status)
	}
	// Each temporary password proves its own company only: it signs in there, no choice asked.
	for _, c := range []struct{ name, password, tenantID string }{
		{"T's temporary password", inT.TemporaryPassword, w.Owner.TenantID},
		{"V's temporary password", inV.TemporaryPassword, w.Victim.TenantID},
	} {
		if got := f.RawLogin(t, m.Email, c.password); !got.MustChangePassword || hosttest.TenantOfToken(t, got.AccessToken) != c.tenantID {
			t.Errorf("%s: tenant %s, must change %v; want %s, change asked", c.name, hosttest.TenantOfToken(t, got.AccessToken), got.MustChangePassword, c.tenantID)
		}
	}
}
