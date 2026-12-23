package command_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"testing"
	"time"
)

// Ported from the pre-authority user_authz_test.go: input rejection, not-found,
// idempotency and the happy paths, now through the authority-aware handlers
// with an Administrator actor over members that hold no role.

func TestAssignUserRole_AddsAssignment(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	if err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{
		TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: w.adminActor(t),
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := target.RoleAssignments(); len(got) != 1 || got[0] != w.exec.ID() {
		t.Errorf("RoleAssignments = %v, want [%v]", got, w.exec.ID())
	}
}

func TestRevokeUserRole_RemovesAssignment(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t, w.exec)
	if err := w.handlers().revoke.Handle(t.Context(), command.RevokeUserRoleCommand{
		TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: w.adminActor(t),
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := target.RoleAssignments(); len(got) != 0 {
		t.Errorf("RoleAssignments = %v, want empty", got)
	}
}

func TestRevokeUserRole_NonExistentAssignment_Idempotent(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	if err := w.handlers().revoke.Handle(t.Context(), command.RevokeUserRoleCommand{
		TenantID: awTenant, MembershipID: target.ID(), RoleID: role.ID("0190a000-0000-7000-8000-0000000000ee"), Actor: w.adminActor(t),
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := target.PullEvents(); len(got) != 0 {
		t.Errorf("PullEvents len = %d, want 0 (idempotent revoke)", len(got))
	}
}

func TestReplaceUserPermissionOverrides_RejectsUnknownPermission(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
		TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target), GrantedNames: []string{"not.a.permission"}, Actor: w.adminActor(t),
	})
	if !errors.Is(err, command.ErrPermissionUnknown) {
		t.Fatalf("err = %v, want ErrPermissionUnknown", err)
	}
}

func TestReplaceUserPermissionOverrides_GrantsAndRevokes_BothApplied(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	if err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
		TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target), Actor: w.adminActor(t),
		// owner ruling 2026-11-21: identity.users.create is admin-tier-only, so this member (no role) is given another name.
		GrantedNames: []string{permission.IdentityPermissions.Tenants.View, permission.IdentityPermissions.Crm.Leads.Read},
		RevokedNames: []string{permission.IdentityPermissions.Users.Unlock, permission.IdentityPermissions.Users.Deactivate}, // a managed name here is refused (G2n S1)
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := len(target.GrantedPermissions()); got != 2 {
		t.Errorf("GrantedPermissions count = %d, want 2", got)
	}
	if got := len(target.RevokedPermissions()); got != 2 {
		t.Errorf("RevokedPermissions count = %d, want 2", got)
	}
}

func TestRemoveUserManager_AlreadyNoManager_Idempotent(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	if err := w.handlers().clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{
		TenantID: awTenant, MembershipID: target.ID(), Actor: w.adminActor(t),
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := target.PullEvents(); len(got) != 0 {
		t.Errorf("PullEvents len = %d, want 0 (idempotent)", len(got))
	}
}

func TestAuthzHandlers_InputRejections(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.handlers()
	actor := w.adminActor(t)
	someM, someR := memberid.ID("11111111-1111-1111-1111-111111111111"), role.ID("44444444-4444-4444-4444-444444444444")
	cases := map[string]error{
		"AssignUserRole zero tenant":      h.assign.Handle(t.Context(), command.AssignUserRoleCommand{MembershipID: someM, RoleID: someR, Actor: actor}),
		"AssignUserRole zero membership":  h.assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, RoleID: someR, Actor: actor}),
		"AssignUserRole zero role":        h.assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: someM, Actor: actor}),
		"RevokeUserRole zero tenant":      h.revoke.Handle(t.Context(), command.RevokeUserRoleCommand{MembershipID: someM, RoleID: someR, Actor: actor}),
		"RevokeUserRole zero membership":  h.revoke.Handle(t.Context(), command.RevokeUserRoleCommand{TenantID: awTenant, RoleID: someR, Actor: actor}),
		"RevokeUserRole zero role":        h.revoke.Handle(t.Context(), command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: someM, Actor: actor}),
		"AssignUserManager zero manager":  h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: someM, Actor: actor}),
		"AssignUserManager zero tenant":   h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{MembershipID: someM, ManagerID: someM, Actor: actor}),
		"RemoveUserManager zero tenant":   h.clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{MembershipID: someM, Actor: actor}),
		"ReplaceOverrides zero tenant":    h.override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{MembershipID: someM, Actor: actor}),
		"ReplaceOverrides zero member":    h.override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, Actor: actor}),
		"AssignUserManager self (raw id)": h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: someM, ManagerID: someM, Actor: actor}),
	}
	for name, err := range cases {
		if err == nil {
			t.Errorf("%s: expected an error, got nil", name)
		}
	}
	if w.lock.calls != 0 {
		t.Errorf("lock taken %d times for rejected input, want 0", w.lock.calls)
	}
}

func TestAuthzHandlers_NotFound(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.handlers()
	actor := w.adminActor(t)
	bad := memberid.ID("99999999-9999-9999-9999-999999999999")
	mgr := w.member(t, w.manager)
	cases := map[string]error{
		"AssignRole":       h.assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: bad, RoleID: w.exec.ID(), Actor: actor}),
		"RevokeRole":       h.revoke.Handle(t.Context(), command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: bad, RoleID: w.exec.ID(), Actor: actor}),
		"ReplaceOverrides": h.override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: bad, Actor: actor}),
		"AssignManager":    h.setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: bad, ManagerID: mgr.ID(), Actor: actor}),
		"RemoveManager":    h.clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: bad, Actor: actor}),
		"Deactivate":       h.deact.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: bad, Reason: "x", Actor: actor}),
		"Reactivate":       h.react.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: bad, Actor: actor}),
	}
	for name, err := range cases {
		if !errors.Is(err, command.ErrUserNotFound) {
			t.Errorf("%s: err = %v, want ErrUserNotFound", name, err)
		}
	}
	// a membership of ANOTHER tenant is invisible, not forbidden
	if err := h.react.Handle(t.Context(), command.ReactivateUserCommand{TenantID: tenancy.ID("55555555-5555-5555-5555-555555555555"), MembershipID: mgr.ID(), Actor: actor}); !errors.Is(err, command.ErrUserNotFound) && !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("cross-tenant target: %v", err)
	}
}

// TestReplaceUserPermissionOverrides_RevokedDuplicatesStoredOnce: the same
// revoked name listed twice is one revocation (it used to reach the primary
// key and answer 500).
func TestReplaceUserPermissionOverrides_RevokedDuplicatesStoredOnce(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	n := permission.IdentityPermissions.Users.Unlock
	if err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
		TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target), Actor: w.adminActor(t), RevokedNames: []string{n, n, n},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := len(target.RevokedPermissions()); got != 1 {
		t.Errorf("revoked count = %d, want 1", got)
	}
}

// TestReplaceUserPermissionOverrides_NameInBothListsIsAFieldError: a name that
// is both granted and revoked is refused before anything is locked or loaded,
// naming the field and the name.
func TestReplaceUserPermissionOverrides_NameInBothListsIsAFieldError(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	n := permission.IdentityPermissions.Users.Unlock
	err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
		TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target), Actor: w.adminActor(t), GrantedNames: []string{n}, RevokedNames: []string{n},
	})
	if !errors.Is(err, command.ErrOverridesConflict) {
		t.Fatalf("err = %v, want ErrOverridesConflict", err)
	}
	var ce *command.OverridesConflictError
	if !errors.As(err, &ce) || len(ce.Names) != 1 || ce.Names[0] != n {
		t.Fatalf("err = %#v, want an OverridesConflictError naming %s", err, n)
	}
	if w.lock.calls != 0 {
		t.Errorf("tenant lock taken %d times for a malformed request", w.lock.calls)
	}
	if len(target.GrantedPermissions())+len(target.RevokedPermissions()) != 0 {
		t.Errorf("a refused replace changed the overrides")
	}
}

// formVersion is the overrides version a form opened at `at` holds for m: what
// GET /users/{id} hands a caller who may change them (the live set at `at`).
func (w *authzWorld) formVersion(t *testing.T, m *membership.Membership, at time.Time) string {
	t.Helper()
	var roles []*role.Role
	if ids := m.RoleAssignments(); len(ids) > 0 {
		var err error
		if roles, err = w.roles.GetByIDsIncludingInactive(t.Context(), awTenant, ids); err != nil {
			t.Fatalf("form version: load roles: %v", err)
		}
	}
	member, err := authority.MemberOf(m, roles, at, authority.NewPersonState(true, false))
	if err != nil {
		t.Fatalf("form version: %v", err)
	}
	return member.Overrides().Version()
}

// ver is [authzWorld.formVersion] at the handlers' own clock: a form opened
// the instant it is saved.
func (w *authzWorld) ver(t *testing.T, m *membership.Membership) string {
	t.Helper()
	return w.formVersion(t, m, awClock())
}

// A save carries the version of the overrides its form was opened on. When the
// live overrides are no longer that state, the save is refused and nothing is
// stored: the two ways the review found a stale form silently changing access.
func TestReplaceOverrides_AStaleFormChangesNothing(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x, y := p.Crm.Leads.Assign, p.Inventory.Catalog.Manage
	type world struct {
		w     *authzWorld
		exec  *membership.Membership
		owner authority.Actor
	}
	setup := func(t *testing.T, grants ...membership.GrantedOverride) world {
		t.Helper()
		w := newAuthzWorld(t)
		exec := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()}, GrantedPermissions: grants})
		ownerM := w.member(t, w.owner)
		// an owner holds every name, so no ceiling refuses these saves: only the precondition can
		return world{w: w, exec: exec, owner: actorAs(t, ownerM.ID(), authority.RankOwner, tenantAdminEffective()...)}
	}
	later := func() time.Time { return testNow.Add(2 * time.Hour) }

	t.Run("a grant that expired after the form opened is not stored permanent", func(t *testing.T) {
		t.Parallel()
		expires := testNow.Add(time.Hour)
		s := setup(t, membership.GrantedOverride{Permission: permission.FromConstant(x), ExpiresAt: expires})
		opened := s.w.formVersion(t, s.exec, testNow) // the grant is live: the form lists it
		err := s.w.handlersAt(later).override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
			TenantID: awTenant, MembershipID: s.exec.ID(), GrantedNames: []string{x}, OverridesVersion: opened, Actor: s.owner})
		if !errors.Is(err, command.ErrOverridesChanged) {
			t.Fatalf("err = %v, want ErrOverridesChanged (the grant expired between the read and the save)", err)
		}
		got := s.exec.GrantedPermissions()
		if len(got) != 1 || !got[0].ExpiresAt.Equal(expires) {
			t.Fatalf("grants after the refused save = %+v, want the expired grant untouched (never permanent)", got)
		}
		if len(s.w.rotations) != 0 {
			t.Errorf("a refused save rotated the member's stamp: %v", s.w.rotations)
		}
	})

	t.Run("an approval that landed after the form opened is not erased", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		opened := s.w.ver(t, s.exec) // no overrides yet
		expires := testNow.Add(72 * time.Hour)
		if err := s.w.members.UpdateByID(t.Context(), awTenant, s.exec.ID(), func(m *membership.Membership) (bool, error) {
			return true, m.GrantPermission(permission.FromConstant(y), expires, testNow) // what an approval writes
		}); err != nil {
			t.Fatalf("approve: %v", err)
		}
		err := s.w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
			TenantID: awTenant, MembershipID: s.exec.ID(), GrantedNames: []string{x}, OverridesVersion: opened, Actor: s.owner})
		if !errors.Is(err, command.ErrOverridesChanged) {
			t.Fatalf("err = %v, want ErrOverridesChanged (a grant was approved after the read)", err)
		}
		got := s.exec.GrantedPermissions()
		if len(got) != 1 || got[0].Permission.Name() != y || !got[0].ExpiresAt.Equal(expires) {
			t.Fatalf("grants after the refused save = %+v, want only the approved %s until %v", got, y, expires)
		}
	})

	t.Run("a revocation saved by someone else is not undone", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		opened := s.w.ver(t, s.exec)
		h := s.w.handlers().override
		if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: s.exec.ID(),
			RevokedNames: []string{p.Crm.Leads.Read}, OverridesVersion: opened, Actor: s.owner}); err != nil {
			t.Fatalf("the first save: %v", err)
		}
		err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: s.exec.ID(),
			GrantedNames: []string{x}, OverridesVersion: opened, Actor: s.owner})
		if !errors.Is(err, command.ErrOverridesChanged) {
			t.Fatalf("a second save from the same form: err = %v, want ErrOverridesChanged", err)
		}
		if got := s.exec.RevokedPermissions(); len(got) != 1 || got[0].Name() != p.Crm.Leads.Read {
			t.Fatalf("revoked after the refused save = %v, want the first save's revocation kept", got)
		}
	})

	t.Run("a save without a version is refused, on an empty set too", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		for _, v := range []string{"", " ", "ov1-", authority.Overrides{Revoked: []string{x}}.Version()} {
			err := s.w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{
				TenantID: awTenant, MembershipID: s.exec.ID(), GrantedNames: []string{x}, OverridesVersion: v, Actor: s.owner})
			if !errors.Is(err, command.ErrOverridesChanged) {
				t.Errorf("version %q: err = %v, want ErrOverridesChanged", v, err)
			}
		}
		if got := s.exec.GrantedPermissions(); len(got) != 0 {
			t.Fatalf("grants = %+v, want none stored", got)
		}
	})

	t.Run("the matching version saves, and the next save needs the new one", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		h := s.w.handlers().override
		first := s.w.ver(t, s.exec)
		if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: s.exec.ID(),
			GrantedNames: []string{x}, OverridesVersion: first, Actor: s.owner}); err != nil {
			t.Fatalf("save: %v", err)
		}
		if got := s.exec.GrantedPermissions(); len(got) != 1 || got[0].Permission.Name() != x {
			t.Fatalf("grants = %+v, want %s", got, x)
		}
		second := s.w.ver(t, s.exec)
		if second == first {
			t.Fatal("the version did not change with the overrides")
		}
		if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: s.exec.ID(),
			GrantedNames: []string{x, y}, OverridesVersion: second, Actor: s.owner}); err != nil {
			t.Fatalf("save from a fresh read: %v", err)
		}
	})

	t.Run("a live time-bound grant re-sent with its version keeps its expiry", func(t *testing.T) {
		t.Parallel()
		expires := testNow.Add(time.Hour)
		s := setup(t, membership.GrantedOverride{Permission: permission.FromConstant(x), ExpiresAt: expires})
		if err := s.w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: s.exec.ID(),
			GrantedNames: []string{x, y}, OverridesVersion: s.w.ver(t, s.exec), Actor: s.owner}); err != nil {
			t.Fatalf("save: %v", err)
		}
		for _, g := range s.exec.GrantedPermissions() {
			if g.Permission.Name() == x && !g.ExpiresAt.Equal(expires) {
				t.Errorf("%s expires %v after the save, want its original %v", x, g.ExpiresAt, expires)
			}
		}
	})
}

// Authority is decided before the precondition: a caller who may not act on the
// member is refused by rank whatever version they send, so the answer never
// tells them whether a guessed version matched. A caller who may act on the
// member but sends a stale version is told the form is stale before the ceiling
// is consulted (the stale form's names are not what they meant to grant).
func TestReplaceOverrides_RankIsDecidedBeforeTheVersion(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	w := newAuthzWorld(t)
	exec := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()},
		GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: testNow.Add(time.Hour)}}})
	peerM := w.member(t, w.exec)
	peer := actorAs(t, peerM.ID(), authority.RankUser, p.Crm.Leads.Read)
	mgrM := w.member(t, w.manager)
	mgr := actorAs(t, mgrM.ID(), authority.RankManager, p.Crm.Leads.Read) // may act on exec; does not hold X
	h := w.handlers().override
	for _, v := range []string{"", "stale", w.ver(t, exec)} {
		err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(),
			GrantedNames: []string{x}, OverridesVersion: v, Actor: peer})
		if !errors.Is(err, authority.ErrInsufficientRank) || errors.Is(err, command.ErrOverridesChanged) {
			t.Errorf("a peer with version %q: err = %v, want ErrInsufficientRank and never ErrOverridesChanged", v, err)
		}
	}
	// the manager's form predates the expiry: stale, so the conflict, not the ceiling
	err := w.handlersAt(func() time.Time { return testNow.Add(2 * time.Hour) }).override.Handle(t.Context(),
		command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(),
			GrantedNames: []string{x}, OverridesVersion: w.ver(t, exec), Actor: mgr})
	if !errors.Is(err, command.ErrOverridesChanged) || errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("a senior with a stale form: err = %v, want ErrOverridesChanged", err)
	}
}

// tenant_status_session_test.go — final fix round, commit 2: the members of a
// suspended or deleted company cannot sign in or refresh, and an idle session ends.
// The tests drive the real handlers over the per-aggregate fakes; the database-level
// flow (registration -> first login, suspension revoking live sessions) is in
// tenant_status_flow_integration_test.go.

const tenantStatusPlain = "correct horse battery staple"

// ----- login ---------------------------------------------------------------------

// seedTenantMember seeds one member whose tenant the router reports in status.
func seedTenantMember(t *testing.T, rig wiredLoginRig, status tenant.Status) (*person.Person, func() int) {
	t.Helper()
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, tenantStatusPlain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	rig.router.tenantStatus = status
	return p, func() int {
		fams, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
		if err != nil {
			t.Fatal(err)
		}
		return len(fams)
	}
}

func loginAs(t *testing.T, rig wiredLoginRig, p *person.Person, password string) error {
	t.Helper()
	_, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: password, DeviceLabel: "d"})
	return err
}

func TestLogin_SuspendedTenant_CorrectPasswordIsRefusedAsTenantSuspended(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	p, families := seedTenantMember(t, rig, tenant.StatusSuspended)

	err := loginAs(t, rig, p, tenantStatusPlain)
	if !errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("suspended tenant, right password = %v, want ErrTenantSuspended", err)
	}
	if errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatal("tenant_suspended must be its own answer, not invalid_credentials")
	}
	if n := families(); n != 0 {
		t.Fatalf("%d refresh families for a refused login, want 0", n)
	}
}

// The distinct answer is only ever given after the password was verified: a wrong
// password for a member of a suspended tenant answers exactly what a wrong password
// answers anywhere else.
func TestLogin_SuspendedTenant_WrongPasswordIsAnOrdinaryWrongPassword(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	p, families := seedTenantMember(t, rig, tenant.StatusSuspended)

	err := loginAs(t, rig, p, "not the password at all")
	if !errors.Is(err, command.ErrInvalidCredentials) || errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("suspended tenant, wrong password = %v, want ErrInvalidCredentials and nothing more specific", err)
	}
	if n := families(); n != 0 {
		t.Fatalf("%d refresh families, want 0", n)
	}
}

// Owner ruling 2026-11-21: "If a Company is not Active no one can login from that
// org." Pending members are refused after the password check,
// with their own answer; the unknown/wrong-password surfaces do not change.
func TestLogin_NotActiveTenant_CorrectPasswordIsRefusedAsTenantNotActive(t *testing.T) {
	t.Parallel()
	for _, status := range []tenant.Status{tenant.StatusPending} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			rig := newLoginRig(t)
			p, families := seedTenantMember(t, rig, status)

			err := loginAs(t, rig, p, tenantStatusPlain)
			if !errors.Is(err, command.ErrTenantNotActive) {
				t.Fatalf("%s tenant, right password = %v, want ErrTenantNotActive", status, err)
			}
			if errors.Is(err, command.ErrTenantSuspended) || errors.Is(err, command.ErrInvalidCredentials) {
				t.Fatalf("%s tenant answered %v: must be its own answer", status, err)
			}
			if n := families(); n != 0 {
				t.Fatalf("%d refresh families for a refused login, want 0", n)
			}
			// Enumeration: a wrong password is the ordinary wrong password.
			if err := loginAs(t, rig, p, "not the password at all"); !errors.Is(err, command.ErrInvalidCredentials) || errors.Is(err, command.ErrTenantNotActive) {
				t.Fatalf("%s tenant, wrong password = %v, want ErrInvalidCredentials and nothing more specific", status, err)
			}
		})
	}
}

// A company registered by an operator is created active (the controller default,
// ADR 0069), so its first admin signs in: registration -> first login.
func TestLogin_RegisteredTenant_FirstAdminSignsIn(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	out, err := b2NewRegisterHandler(deps).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	tn, err := deps.tenants.GetByID(t.Context(), out.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	rig := newLoginRig(t)
	p := newTestPerson(t)
	m := activeMembership(t, p, tn)
	seedLoginCandidate(t, rig, p, m, tenantStatusPlain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	rig.router.tenantStatus = tn.Status() // what the router reads for the registered tenant
	if err := loginAs(t, rig, p, tenantStatusPlain); err != nil {
		t.Fatalf("first admin of a just-registered tenant (status %s) = %v, want a session", tn.Status(), err)
	}
}

func TestLogin_ReactivatedTenant_SignsInAgain(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	p, families := seedTenantMember(t, rig, tenant.StatusSuspended)
	if err := loginAs(t, rig, p, tenantStatusPlain); !errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("while suspended: %v", err)
	}
	rig.router.tenantStatus = tenant.StatusActive
	if err := loginAs(t, rig, p, tenantStatusPlain); err != nil {
		t.Fatalf("after reactivation: %v", err)
	}
	if n := families(); n != 1 {
		t.Fatalf("%d families, want 1", n)
	}
}

// ----- refresh -------------------------------------------------------------------

func suspendTenantOn(t *testing.T, rig *refreshRig, tn *tenant.Tenant) {
	t.Helper()
	if err := rig.tenants.UpdateByID(t.Context(), tn.ID(), func(loaded *tenant.Tenant) (bool, error) {
		return true, loaded.Suspend("payment overdue", testNow)
	}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
}

func TestRefresh_SuspendedTenant_IsRejectedAndTheFamilyRevoked(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	suspendTenantOn(t, rig, fx.tenant)

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("suspended tenant refresh = %v, want ErrRefreshRejected + ErrTenantSuspended", err)
	}
	if res.AccessToken != "" || res.RefreshTokenPlain != "" {
		t.Fatalf("a token was minted for a suspended tenant: %+v", res)
	}
	fam, gerr := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if gerr != nil {
		t.Fatal(gerr)
	}
	if !fam.IsRevoked() || fam.RevokeReason() != "tenant_suspended" {
		t.Fatalf("family revoked=%v reason=%q, want revoked with tenant_suspended", fam.IsRevoked(), fam.RevokeReason())
	}
}

// Owner ruling 2026-11-21: a pending company's sessions end at
// the next refresh, with reason tenant_not_active, and the family is revoked with the
// same reason.
func TestRefresh_NotActiveTenant_IsRejectedWithItsReasonAndTheFamilyRevoked(t *testing.T) {
	t.Parallel()
	for _, status := range []tenant.Status{tenant.StatusPending} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			rig := newRefreshRig(t)
			fx := seedFullRefreshFixture(t, rig)
			if err := rig.tenants.UpdateByID(t.Context(), fx.tenant.ID(), func(loaded *tenant.Tenant) (bool, error) {
				return true, setStatusPending(loaded)
			}); err != nil {
				t.Fatalf("move tenant to %s: %v", status, err)
			}

			res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
			if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrTenantNotActive) {
				t.Fatalf("%s tenant refresh = %v, want ErrRefreshRejected + ErrTenantNotActive", status, err)
			}
			if res.AccessToken != "" || res.RefreshTokenPlain != "" {
				t.Fatalf("a token was minted for a %s tenant: %+v", status, res)
			}
			fam, gerr := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
			if gerr != nil {
				t.Fatal(gerr)
			}
			if !fam.IsRevoked() || fam.RevokeReason() != "tenant_not_active" {
				t.Fatalf("family revoked=%v reason=%q, want revoked with tenant_not_active", fam.IsRevoked(), fam.RevokeReason())
			}
		})
	}
}

// setStatusPending rebuilds the tenant as the pending one a future self-signup flow
// would create (the aggregate has no transition INTO pending; the snapshot does).
func setStatusPending(tn *tenant.Tenant) error {
	*tn = *tenant.UnmarshalFromDB(tenant.Snapshot{
		ID: tn.ID(), Slug: tn.Slug(), LegalName: tn.LegalName(), DisplayName: tn.DisplayName(),
		Status: tenant.StatusPending, CreatedAt: tn.CreatedAt(),
	})
	return nil
}

// The family revoked while the tenant was suspended stays dead after the tenant is
// reactivated: the member signs in again, the old session does not come back.
func TestRefresh_ReactivatedTenant_DoesNotResurrectTheRevokedFamily(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	suspendTenantOn(t, rig, fx.tenant)
	if _, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext}); !errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("while suspended: %v", err)
	}
	if err := rig.tenants.UpdateByID(t.Context(), fx.tenant.ID(), func(loaded *tenant.Tenant) (bool, error) {
		return true, loaded.Activate(testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext}); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("after reactivation the revoked family must stay dead: %v", err)
	}
}

// ----- idle timeout --------------------------------------------------------------

const (
	idleTestIdle = 2 * time.Hour
	idleTestAbs  = 14 * 24 * time.Hour
)

// newIdleRig builds the rig with a real idle lifetime and a family whose first token
// was minted the way login mints it (idle lifetime).
func newIdleRig(t *testing.T, clock *time.Time) (*refreshRig, refreshFixture) {
	t.Helper()
	rig := newRefreshRigIdleGrace(t, idleTestIdle, 30*time.Second, clock)
	return rig, seedFullRefreshFixtureTTL(t, rig, idleTestIdle)
}

func TestRefresh_Idle_AnUnusedSessionEndsAndIsRevoked(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig, fx := newIdleRig(t, &clock)

	// Used one hour in: allowed, and the new token lives a fresh idle lifetime.
	clock = testNow.Add(time.Hour)
	res, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatalf("refresh inside the idle lifetime: %v", err)
	}
	// Idle for a second past the idle lifetime counted from THAT refresh.
	clock = clock.Add(idleTestIdle + time.Second)
	_, err = graceRefresh(t, rig, res.RefreshTokenPlain)
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionExpired) {
		t.Fatalf("idle past the lifetime: %v, want ErrRefreshRejected + ErrSessionExpired", err)
	}
	fam, gerr := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, res.RefreshTokenPlain))
	if gerr != nil {
		t.Fatal(gerr)
	}
	if !fam.IsRevoked() || fam.RevokeReason() != refreshtoken.RevokeReasonIdleTimeout {
		t.Fatalf("family revoked=%v reason=%q, want idle_timeout", fam.IsRevoked(), fam.RevokeReason())
	}
}

func TestRefresh_Idle_ExactlyAtTheIdleDeadlineStillRefreshes(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig, fx := newIdleRig(t, &clock)
	clock = testNow.Add(idleTestIdle)
	if _, err := graceRefresh(t, rig, fx.plaintext); err != nil {
		t.Fatalf("at the idle deadline: %v", err)
	}
}

func TestRefresh_Idle_ActiveUseNeverPassesTheAbsoluteDeadline(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig, fx := newIdleRig(t, &clock)
	plain := fx.plaintext
	for clock.Add(time.Hour).Before(testNow.Add(idleTestAbs)) {
		clock = clock.Add(time.Hour)
		res, err := graceRefresh(t, rig, plain)
		if err != nil {
			t.Fatalf("hourly refresh at %v: %v", clock, err)
		}
		plain = res.RefreshTokenPlain
	}
	clock = testNow.Add(idleTestAbs + time.Second)
	if _, err := graceRefresh(t, rig, plain); !errors.Is(err, command.ErrSessionExpired) {
		t.Fatalf("past the absolute lifetime: %v, want ErrSessionExpired", err)
	}
	fam, gerr := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, plain))
	if gerr != nil {
		t.Fatal(gerr)
	}
	if fam.RevokeReason() != refreshtoken.RevokeReasonAbsoluteTTL {
		t.Fatalf("reason = %q, want absolute_ttl (the absolute deadline came first)", fam.RevokeReason())
	}
}

func TestRefresh_Idle_AGraceReplayExtendsNothing(t *testing.T) {
	t.Parallel()
	clock := testNow
	rig, fx := newIdleRig(t, &clock)
	clock = testNow.Add(time.Hour)
	first, err := graceRefresh(t, rig, fx.plaintext)
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(20 * time.Second)
	if _, err := graceRefresh(t, rig, fx.plaintext); err != nil {
		t.Fatalf("grace replay: %v", err)
	}
	// The successor still dies one idle lifetime after ITS issue, not after the replay.
	clock = testNow.Add(time.Hour).Add(idleTestIdle + time.Second)
	if _, err := graceRefresh(t, rig, first.RefreshTokenPlain); !errors.Is(err, command.ErrSessionExpired) {
		t.Fatalf("successor after its idle lifetime: %v, want ErrSessionExpired (the replay must not extend it)", err)
	}
}

// ----- MaySignIn on the credential-changing commands (item 4) -----------------------

// A deactivated person is refused by change-password and the email-change request
// exactly like a suspended one: all of them ask Person.MaySignIn.
func TestChangePassword_DeactivatedPerson_IsRefusedLikeAWrongPassword(t *testing.T) {
	t.Parallel()
	p := newPersonInactive(t)
	repo := seedPersonRepo(t, p)
	h := command.NewChangePasswordHandler(repo, logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp)

	err := h.Handle(t.Context(), command.ChangePasswordCommand{
		PersonID: p.ID(), CurrentPassword: "real-current-pw", NewPassword: "Anything-Stronger-Than-Floor-9!",
	})
	if !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("deactivated person = %v, want ErrIncorrectCurrentPassword", err)
	}
}
