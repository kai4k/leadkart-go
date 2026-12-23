package command_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest/permissionrequesttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const awTenant = tenancy.ID("33333333-3333-3333-3333-333333333333")

func awID(n int) string  { return fmt.Sprintf("0190b000-0000-7000-8000-%012d", n) }
func awClock() time.Time { return testNow }

type fakeAuthorityLock struct{ calls int }

func (l *fakeAuthorityLock) LockTenantAuthority(_ context.Context, _ tenancy.ID) error {
	l.calls++
	return nil
}

// anyPersons answers GetByID with an active, unlocked person for any id: the
// command tests that do not care about person state need not seed one.
type anyPersons struct {
	person.Repository
}

// UpdateByID runs fn on a synthesised person (nothing is persisted).
func (a anyPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	p, err := a.GetByID(ctx, id)
	if err != nil {
		return err
	}
	_, err = fn(p)
	return err
}

// recordingLogins is a login fake that records the reason of every stamp rotation written
// through it (ADR 0079 amendment: an authority change rotates the stamp of the member's login).
type recordingLogins struct {
	*logintest.FakeRepository
	rotations *[]string
}

// UpdateByID writes through the fake and records the rotations the write drained.
func (r recordingLogins) UpdateByID(ctx context.Context, owner login.Owner, fn func(*login.Login) (bool, error)) error {
	n := len(r.Events)
	if err := r.FakeRepository.UpdateByID(ctx, owner, fn); err != nil {
		return err
	}
	for _, e := range r.Events[n:] {
		if ev, ok := e.(login.SecurityStampRotatedEvent); ok {
			*r.rotations = append(*r.rotations, ev.Reason)
		}
	}
	return nil
}

// recordingLogins is a fresh login store whose stamp rotations land in w.rotations.
func (w *authzWorld) recordingLogins() recordingLogins {
	return recordingLogins{FakeRepository: logintest.NewFakeRepository(), rotations: &w.rotations}
}

// GetByIDs synthesises every requested person, like GetByID.
func (a anyPersons) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	out := make(map[person.ID]*person.Person, len(ids))
	for _, id := range ids {
		p, err := a.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, nil
}

func (anyPersons) GetByID(_ context.Context, id person.ID) (*person.Person, error) {
	addr, err := email.New(strings.ReplaceAll(string(id), "-", "") + "@authz.test")
	if err != nil {
		return nil, err
	}
	return person.New(id, addr, "A", "B", testNow)
}

// authzScopeUoW records the tenant the transaction would be bound to.
type authzScopeUoW struct{ tenants *[]string }

func (u authzScopeUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	id, _ := tenancy.FromContext(ctx)
	*u.tenants = append(*u.tenants, id.String())
	return fn(ctx)
}

type authzWorld struct {
	members *membershiptest.FakeRepository
	// history is the reporting-line history every manager command appends to (ADR 0076 L12).
	history *membershiptest.FakeReportingHistory
	// rotations collects the reason of every stamp rotation the handlers applied.
	rotations                             []string
	roles                                 *roletest.FakeRepository
	lock                                  *fakeAuthorityLock
	owner, admin, manager, teamLead, exec *role.Role
	next                                  int
}

func newAuthzWorld(t *testing.T) *authzWorld {
	t.Helper()
	p := permission.IdentityPermissions
	w := &authzWorld{members: membershiptest.NewFakeRepository(), history: membershiptest.NewFakeReportingHistory(), roles: roletest.NewFakeRepository(), lock: &fakeAuthorityLock{}, next: 100}
	w.owner = w.addRole(t, 1, role.SystemRoles.Tenant.CompanyOwner, true, role.HierarchyLevelOwner, p.Meta.TenantAdmin)
	w.admin = w.addRole(t, 2, role.SystemRoles.Tenant.Administrator, false, role.HierarchyLevelAdmin, p.Meta.TenantAdmin)
	w.manager = w.addRole(t, 3, role.SystemRoles.Tenant.SalesManager, false, role.HierarchyLevelManager, p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Approve)
	w.teamLead = w.addRole(t, 4, role.SystemRoles.Tenant.TeamLead, false, role.HierarchyLevelTeamLead, p.Crm.Leads.Read, p.Roles.Approve)
	w.exec = w.addRole(t, 5, role.SystemRoles.Tenant.SalesExecutive, false, role.HierarchyLevelDefault, p.Crm.Leads.Read)
	return w
}

func (w *authzWorld) addRole(t *testing.T, n int, name string, sys bool, level int, perms ...string) *role.Role {
	t.Helper()
	return w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(n)), TenantID: awTenant, Name: name, IsSystemDefault: sys, HierarchyLevel: level, CreatedAt: testNow, IsActive: true}, perms...)
}

func (w *authzWorld) addRoleSnap(t *testing.T, s role.Snapshot, perms ...string) *role.Role {
	t.Helper()
	for _, name := range perms {
		s.Permissions = append(s.Permissions, permission.FromConstant(name))
	}
	r := role.UnmarshalFromDB(s)
	if err := w.roles.Add(t.Context(), r); err != nil {
		t.Fatalf("add role %s: %v", s.Name, err)
	}
	return r
}

func (w *authzWorld) memberSnap(t *testing.T, s membership.Snapshot) *membership.Membership {
	t.Helper()
	w.next++
	s.ID, s.PersonID, s.TenantID, s.JoinedAt = memberid.ID(awID(w.next)), person.ID(awID(w.next+5000)), awTenant, testNow
	if s.Status == membership.StatusUnknown {
		s.Status = membership.StatusActive
	}
	m := membership.UnmarshalFromDB(s)
	if err := w.members.Add(t.Context(), m); err != nil {
		t.Fatalf("add member: %v", err)
	}
	return m
}

func roleIDs(roles []*role.Role) []role.ID {
	out := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		out = append(out, r.ID())
	}
	return out
}

func (w *authzWorld) memberReporting(t *testing.T, reportsTo memberid.ID, roles ...*role.Role) *membership.Membership {
	t.Helper()
	return w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs(roles), ReportsTo: reportsTo})
}

func (w *authzWorld) member(t *testing.T, roles ...*role.Role) *membership.Membership {
	t.Helper()
	return w.memberReporting(t, "", roles...)
}

func tenantAdminEffective() []string {
	out := []string{permission.IdentityPermissions.Meta.TenantAdmin}
	for _, p := range permission.All() {
		if permission.ImpliedByTenantAdmin(p.Name()) {
			out = append(out, p.Name())
		}
	}
	return out
}

func actorAs(t *testing.T, id memberid.ID, rank authority.Rank, perms ...string) authority.Actor {
	t.Helper()
	r := rank.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: id, TenantID: awTenant, Rank: &r, EffectivePermissions: perms, MayManageRoles: true})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a
}

func superActor(t *testing.T) authority.Actor {
	t.Helper()
	r := authority.RankOwner.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9999)), TenantID: tenancy.ID(awID(9998)), Rank: &r, IsSuperUser: true, MayManageRoles: true})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a
}

// testAdminActor is a rank-Admin actor for tests whose targets hold no role.
func testAdminActor(t *testing.T) authority.Actor {
	t.Helper()
	return actorAs(t, memberid.ID(awID(9997)), authority.RankAdmin, tenantAdminEffective()...)
}

type handlers struct {
	assign   command.AssignUserRoleHandler
	revoke   command.RevokeUserRoleHandler
	override command.ReplaceUserPermissionOverridesHandler
	setMgr   command.AssignUserManagerHandler
	clearMgr command.RemoveUserManagerHandler
	deact    command.MarkMemberLeftHandler
	react    reactivateOnly
}

// reactivateOnly is the reactivation in the error-only shape of the other authority commands
// (the temporary password it answers is asserted in reactivate_user_credentials_test.go).
type reactivateOnly struct{ h command.ReactivateUserHandler }

func (r reactivateOnly) Handle(ctx context.Context, cmd command.ReactivateUserCommand) error {
	_, err := r.h.Handle(ctx, cmd)
	return err
}

func (w *authzWorld) handlersAt(now func() time.Time) handlers {
	l := command.AuthorityLocker(w.lock)
	p, lg := anyPersons{}, w.recordingLogins()
	return handlers{
		assign:   command.NewAssignUserRoleHandler(fakeUoW{}, l, w.members, w.roles, p, lg, testNewStamp, command.NewEmailChangeRerouter(emailchangetest.NewFakeRepository()), now),
		revoke:   command.NewRevokeUserRoleHandler(fakeUoW{}, l, w.members, w.roles, p, lg, testNewStamp, now),
		override: command.NewReplaceUserPermissionOverridesHandler(fakeUoW{}, l, w.members, w.roles, p, lg, testNewStamp, now),
		setMgr:   command.NewAssignUserManagerHandler(fakeUoW{}, l, w.members, w.roles, p, w.history, now),
		clearMgr: command.NewRemoveUserManagerHandler(fakeUoW{}, l, w.members, w.roles, p, w.history, now),
		deact:    command.NewMarkMemberLeftHandler(fakeUoW{}, l, w.members, w.roles, p, lg, testNewStamp, command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), now),
		react:    reactivateOnly{command.NewReactivateUserHandler(fakeUoW{}, l, w.members, w.roles, p, lg, testNewStamp, refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), unlimitedAttempts{}, now)},
	}
}

func (w *authzWorld) handlers() handlers { return w.handlersAt(awClock) }

func TestAuthorityCommands_ZeroActorDeniedBeforeLock(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	h := w.handlers()
	ctx := t.Context()
	cases := map[string]error{
		"assign":        h.assign.Handle(ctx, command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID()}),
		"revoke":        h.revoke.Handle(ctx, command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID()}),
		"overrides":     h.override.Handle(ctx, command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: target.ID()}),
		"set manager":   h.setMgr.Handle(ctx, command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: target.ID(), ManagerID: memberid.ID(awID(900))}),
		"clear manager": h.clearMgr.Handle(ctx, command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: target.ID()}),
		"deactivate":    h.deact.Handle(ctx, command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: target.ID(), Reason: "x"}),
		"reactivate":    h.react.Handle(ctx, command.ReactivateUserCommand{TenantID: awTenant, MembershipID: target.ID()}),
	}
	for name, err := range cases {
		if !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("%s: err=%v, want ErrNoAuthority", name, err)
		}
	}
	if w.lock.calls != 0 {
		t.Fatalf("lock taken %d times for a zero actor, want 0", w.lock.calls)
	}
}

func TestAuthorityCommands_TransactionIsBoundToTheTargetTenant(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	var bound []string
	h := command.NewAssignUserRoleHandler(authzScopeUoW{tenants: &bound}, w.lock, w.members, w.roles, anyPersons{}, logintest.NewFakeRepository(), testNewStamp, command.NewEmailChangeRerouter(emailchangetest.NewFakeRepository()), awClock)
	// the request context carries ANOTHER tenant (an operator's home tenant)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(awID(4242)))
	if err := h.Handle(ctx, command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: w.adminActor(t)}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(bound) != 1 || bound[0] != awTenant.String() {
		t.Fatalf("transaction bound to %v, want [%s]", bound, awTenant)
	}
}

func TestAssignUserRole_RankAndCeiling(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	adminM := w.member(t, w.admin)
	target := w.member(t)
	h := w.handlers().assign
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.manager.ID(), Actor: admin}); err != nil {
		t.Fatalf("admin assigns manager role: %v", err)
	}
	if w.lock.calls != 1 {
		t.Fatalf("lock calls = %d, want 1", w.lock.calls)
	}
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.admin.ID(), Actor: admin}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("admin assigns admin role: %v, want ErrInsufficientRank", err)
	}
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.owner.ID(), Actor: admin}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("admin assigns Company Owner: %v, want ErrInsufficientRank", err)
	}
	router := w.addRole(t, 6, "Lead Router", false, 40, permission.IdentityPermissions.Crm.Leads.Assign)
	mgrM := w.member(t, w.manager)
	mgr := actorAs(t, mgrM.ID(), authority.RankManager, permission.IdentityPermissions.Crm.Leads.Read)
	exec := w.member(t)
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: exec.ID(), RoleID: router.ID(), Actor: mgr}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Fatalf("manager confers unheld via role: %v", err)
	}
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: exec.ID(), RoleID: role.ID(awID(777)), Actor: admin}); !errors.Is(err, command.ErrRoleNotFound) {
		t.Fatalf("unknown role: %v", err)
	}
	gone := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(778)), TenantID: awTenant, Name: "Gone", HierarchyLevel: 60, CreatedAt: testNow})
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: exec.ID(), RoleID: gone.ID(), Actor: admin}); !errors.Is(err, role.ErrInactive) {
		t.Fatalf("inactive role: %v, want role.ErrInactive (an inactive role takes no new holder)", err)
	}
}

func TestAssignUserRole_SelfAndOperator(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	adminM := w.member(t, w.admin)
	h := w.handlers().assign
	self := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: adminM.ID(), RoleID: w.exec.ID(), Actor: self}); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("self assign: %v, want ErrSelfTarget", err)
	}
	// an exempt platform operator whose HOME tenant is another one acts here
	rank := authority.RankOwner.Int()
	op, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(8001)), TenantID: tenancy.ID(awID(8002)), Rank: &rank,
		EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage}, IsPlatformOperator: true})
	if err != nil {
		t.Fatal(err)
	}
	target := w.member(t)
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: op}); err != nil {
		t.Fatalf("exempt operator in another tenant: %v", err)
	}
}

func TestRevokeUserRole_RankAndLastOwner(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	owner1 := w.member(t, w.owner)
	h := w.handlers().revoke
	cmd := command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: owner1.ID(), RoleID: w.owner.ID(), Actor: superActor(t)}
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("last owner: %v", err)
	}
	owner2 := w.member(t, w.owner)
	adminM := w.member(t, w.admin)
	cmd.Actor = actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("admin revokes owner role: %v, want ErrInsufficientRank", err)
	}
	cmd.Actor = superActor(t)
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("with a second owner: %v", err)
	}
	// owner2 is now the last one again
	cmd.MembershipID = owner2.ID()
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("second revoke: %v, want ErrLastOwnerProtected", err)
	}
}

func TestRevokeUserRole_DeletedRoleIsRevokedOnRankAlone(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	gone := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(779)), TenantID: awTenant, Name: "Gone", HierarchyLevel: 60, CreatedAt: testNow},
		permission.IdentityPermissions.Crm.Leads.Assign)
	holder := w.member(t, w.exec, gone) // a soft-deleted role in the assigned set must still load
	h := w.handlers().revoke
	mgrM := w.member(t, w.manager)
	mgr := actorAs(t, mgrM.ID(), authority.RankManager) // holds nothing: no ceiling applies to a deleted role
	if err := h.Handle(t.Context(), command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: holder.ID(), RoleID: gone.ID(), Actor: mgr}); err != nil {
		t.Fatalf("revoke deleted role: %v", err)
	}
	if got := holder.RoleAssignments(); len(got) != 1 || got[0] != w.exec.ID() {
		t.Fatalf("assignments = %v, want only the exec role", got)
	}
}

func TestAuthorityCommands_DanglingRoleAssignmentIsInconsistentNotInternal(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	dangling := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{role.ID(awID(31337))}})
	adminM := w.member(t, w.admin)
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	h := w.handlers()
	err := h.deact.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: dangling.ID(), Reason: "x", Actor: admin})
	if !errors.Is(err, command.ErrMemberRolesInconsistent) || errors.Is(err, authority.ErrNoAuthority) {
		t.Fatalf("err = %v, want ErrMemberRolesInconsistent only", err)
	}
	if dangling.Status() != membership.StatusActive {
		t.Fatal("a member with unloadable roles was changed")
	}
}

func TestMarkMemberLeft_RankAndLastOwner(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	owner1 := w.member(t, w.owner)
	h := w.handlers().deact
	err := h.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: owner1.ID(), Reason: "offboarding test", Actor: superActor(t)})
	if !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("err = %v", err)
	}
	owner2 := w.member(t, w.owner)
	adminM := w.member(t, w.admin)
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: owner2.ID(), Reason: "rank test", Actor: admin}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("admin deactivates owner: %v, want ErrInsufficientRank", err)
	}
	ownerActor := actorAs(t, owner1.ID(), authority.RankOwner, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: owner2.ID(), Reason: "owner removes owner", Actor: ownerActor}); err != nil {
		t.Fatalf("owner deactivates the other owner: %v", err)
	}
	if err := h.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: owner1.ID(), Reason: "last", Actor: superActor(t)}); !errors.Is(err, authority.ErrLastOwnerProtected) {
		t.Fatalf("owner1 is the last active owner again: %v", err)
	}
}

func TestReactivateUser_Rank(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	owner := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.owner.ID()}, Status: membership.StatusLeft})
	adminM := w.member(t, w.admin)
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	h := w.handlers().react
	// Reactivation issues a fresh temporary password (re-review 2 RR2-C1): an owner's sign-in
	// is LeadKart staff's.
	if err := h.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: owner.ID(), Actor: admin}); !errors.Is(err, authority.ErrCredentialsStaffOnly) {
		t.Fatalf("admin reactivates owner: %v", err)
	}
	if err := h.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: owner.ID(), Actor: staffActor(t, true, person.ID(awID(9601)))}); err != nil {
		t.Fatalf("super reactivates owner: %v", err)
	}
}

func TestReplaceOverrides_OwnerProtectedAndDeltaOnly(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	p := permission.IdentityPermissions
	owner1, owner2 := w.member(t, w.owner), w.member(t, w.owner)
	h := w.handlers().override
	ownerActor := actorAs(t, owner1.ID(), authority.RankOwner, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: owner2.ID(), OverridesVersion: w.ver(t, owner2),
		RevokedNames: []string{p.Meta.TenantAdmin}, Actor: ownerActor}); !errors.Is(err, authority.ErrOwnerProtected) {
		t.Fatalf("strip owner: %v", err)
	}
	adminM := w.member(t, w.admin)
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: owner2.ID(), OverridesVersion: w.ver(t, owner2),
		RevokedNames: []string{p.Crm.Leads.Read}, Actor: admin}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("admin changes owner overrides: %v, want ErrInsufficientRank", err)
	}
	mgrM := w.member(t, w.manager)
	exec := w.member(t, w.exec)
	if err := w.members.UpdateByID(t.Context(), awTenant, exec.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.GrantPermission(permission.FromConstant(p.Crm.Leads.Assign), time.Time{}, testNow)
	}); err != nil {
		t.Fatalf("setup grant: %v", err)
	}
	mgr := actorAs(t, mgrM.ID(), authority.RankManager, p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Approve)
	if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec),
		GrantedNames: []string{p.Crm.Leads.Assign, p.Crm.Leads.ReadAll}, Actor: mgr}); err != nil {
		t.Fatalf("unchanged unheld grant must not be checked: %v", err)
	}
	if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec),
		GrantedNames: []string{p.Crm.Leads.ReadAll}, Actor: mgr}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Fatalf("removing an unheld grant: %v", err)
	}
}

// ONE clock: the policy snapshot and the aggregate write use the same
// instant, and the aggregate writes exactly the expiries the policy approved.
func TestReplaceOverrides_OneClockReading(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	setup := func(t *testing.T, expires time.Time) (*authzWorld, *membership.Membership, authority.Actor) {
		t.Helper()
		w := newAuthzWorld(t)
		exec := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()},
			GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: expires}}})
		mgrM := w.member(t, w.manager)
		return w, exec, actorAs(t, mgrM.ID(), authority.RankManager, p.Crm.Leads.Read) // does not hold X
	}
	t.Run("grant expiring between two readings keeps its expiry (one reading taken)", func(t *testing.T) {
		t.Parallel()
		expires := testNow.Add(time.Hour)
		w, exec, mgr := setup(t, expires)
		calls := 0
		clock := func() time.Time { // a second reading would land after the expiry
			calls++
			return testNow.Add(time.Duration(calls-1) * 2 * time.Hour)
		}
		h := w.handlersAt(clock).override
		if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec), GrantedNames: []string{x}, Actor: mgr}); err != nil {
			t.Fatalf("Handle: %v", err)
		}
		if calls != 1 {
			t.Fatalf("clock read %d times, want exactly 1", calls)
		}
		got := exec.GrantedPermissions()
		if len(got) != 1 || !got[0].ExpiresAt.Equal(expires) {
			t.Fatalf("grants after replace = %+v, want X with its original expiry %v (never permanent)", got, expires)
		}
	})
	t.Run("grant expiring exactly now is expired: listing it again is a new grant", func(t *testing.T) {
		t.Parallel()
		w, exec, mgr := setup(t, testNow)
		h := w.handlers().override
		err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec), GrantedNames: []string{x}, Actor: mgr})
		if !errors.Is(err, authority.ErrGrantExceedsAuthority) {
			t.Fatalf("err = %v, want ErrGrantExceedsAuthority", err)
		}
	})
	t.Run("a zero clock reading decides nothing", func(t *testing.T) {
		t.Parallel()
		w, exec, mgr := setup(t, testNow.Add(time.Hour))
		h := w.handlersAt(func() time.Time { return time.Time{} }).override
		err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec), GrantedNames: []string{x}, Actor: mgr})
		if !errors.Is(err, authority.ErrNoAuthority) {
			t.Fatalf("err = %v, want ErrNoAuthority", err)
		}
		if got := exec.GrantedPermissions(); len(got) != 1 || got[0].ExpiresAt.IsZero() {
			t.Fatalf("grants changed: %+v", got)
		}
	})
}

func TestAssignUserManager_Rules(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	adminM := w.member(t, w.admin)
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...)
	mgr1, mgr2 := w.member(t, w.manager), w.member(t, w.manager)
	tlM := w.member(t, w.teamLead)
	exec := w.member(t, w.exec)
	h := w.handlers().setMgr
	run := func(a authority.Actor, sub, mgr memberid.ID) error {
		return h.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub, ManagerID: mgr, Actor: a})
	}
	if err := run(admin, exec.ID(), mgr1.ID()); err != nil {
		t.Fatalf("admin links exec to manager: %v", err)
	}
	if err := run(admin, mgr1.ID(), mgr2.ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Fatalf("lateral: %v", err)
	}
	if err := run(admin, mgr1.ID(), exec.ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Fatalf("upward: %v", err)
	}
	tl := actorAs(t, tlM.ID(), authority.RankTeamLead, permission.IdentityPermissions.Users.Update)
	if err := run(tl, exec.ID(), mgr2.ID()); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("team lead appoints senior / unlinks senior: %v", err)
	}
	if err := run(admin, exec.ID(), memberid.ID(strings.ToUpper(string(exec.ID())))); !errors.Is(err, membership.ErrInvalid) {
		t.Fatalf("uppercase self link: %v", err)
	}
	// a manager appointing themselves over a senior member or a peer is refused
	mgrActor := actorAs(t, mgr1.ID(), authority.RankManager, permission.IdentityPermissions.Users.Update)
	if err := run(mgrActor, adminM.ID(), mgr1.ID()); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("manager over an admin: %v, want ErrInsufficientRank", err)
	}
	if err := run(mgrActor, mgr2.ID(), mgr1.ID()); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("manager over a peer: %v, want ErrInsufficientRank", err)
	}
	// stale upward link mgrStale -> tlStale, then tlStale -> mgrStale would close a cycle
	tlStale := w.member(t, w.teamLead)
	mgrStale := w.memberReporting(t, tlStale.ID(), w.manager)
	if err := run(admin, tlStale.ID(), mgrStale.ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Fatalf("cycle: %v", err)
	}
	// a member whose manager cannot be loaded is not decided without it
	orphan := w.memberReporting(t, memberid.ID(awID(31338)), w.exec)
	if err := run(admin, orphan.ID(), mgr1.ID()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Fatalf("unloadable current manager: %v, want ErrNoAuthority", err)
	}
}

func TestRemoveUserManager_JuniorCannotUnlinkSenior(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	mgrM := w.member(t, w.manager)
	mgrPeer := w.member(t, w.manager)
	tlM := w.member(t, w.teamLead)
	exec := w.memberReporting(t, mgrM.ID(), w.exec)
	h := w.handlers().clearMgr
	cmd := command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: exec.ID()}
	cmd.Actor = actorAs(t, tlM.ID(), authority.RankTeamLead, permission.IdentityPermissions.Users.Update)
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("team lead: %v", err)
	}
	cmd.Actor = actorAs(t, mgrPeer.ID(), authority.RankManager, permission.IdentityPermissions.Users.Update)
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("equal-rank manager: %v", err)
	}
	cmd.Actor = actorAs(t, mgrM.ID(), authority.RankManager, permission.IdentityPermissions.Users.Update)
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("the manager themself: %v", err)
	}
}

// emptyGuard is a PersonChangeGuard over repositories that hold no
// memberships: for handler tests that do not exercise the last-owner guard.
func emptyGuard() command.PersonChangeGuard {
	return command.NewPersonChangeGuard(fakeUoW{}, &fakeAuthorityLock{}, membershiptest.NewFakeRepository(), roletest.NewFakeRepository(), anyPersons{}, logintest.NewFakeRepository(), testNewStamp, awClock)
}

// seedAdmin adds an Administrator role and an active member holding it to the
// given repositories (the tenant of awTenant) and returns the actor a login for
// that member would mint: rank Admin, tenant.admin expanded.
func seedAdmin(t *testing.T, members *membershiptest.FakeRepository, roles *roletest.FakeRepository) authority.Actor {
	t.Helper()
	r := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(awID(8001)), TenantID: awTenant, Name: role.SystemRoles.Tenant.Administrator,
		HierarchyLevel: role.HierarchyLevelAdmin, Permissions: []*permission.Permission{permission.FromConstant(permission.IdentityPermissions.Meta.TenantAdmin)}, CreatedAt: testNow, IsActive: true})
	if err := roles.Add(t.Context(), r); err != nil {
		t.Fatalf("seed admin role: %v", err)
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(8002)), PersonID: person.ID(awID(8003)), TenantID: awTenant,
		Status: membership.StatusActive, JoinedAt: testNow, RoleAssignments: []role.ID{r.ID()}})
	if err := members.Add(t.Context(), m); err != nil {
		t.Fatalf("seed admin member: %v", err)
	}
	return actorAs(t, m.ID(), authority.RankAdmin, tenantAdminEffective()...)
}

// A name listed twice must not make a removal look like "no change": granted
// ["read","read"] for a member holding {read, assign} removes assign.
func TestReplaceOverrides_DuplicateGrantedNamesStillApplyTheRemoval(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	exec := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()},
		GrantedPermissions: []membership.GrantedOverride{
			{Permission: permission.FromConstant(p.Crm.Leads.Read)},
			{Permission: permission.FromConstant(p.Crm.Leads.Assign)},
		}})
	mgrM := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID()},
		GrantedPermissions: []membership.GrantedOverride{
			{Permission: permission.FromConstant(p.Crm.Leads.Read)},
			{Permission: permission.FromConstant(p.Crm.Leads.Assign)},
		}})
	mgr := actorAs(t, mgrM.ID(), authority.RankManager, p.Crm.Leads.Read, p.Crm.Leads.Assign)
	h := w.handlers().override
	if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec),
		GrantedNames: []string{p.Crm.Leads.Read, p.Crm.Leads.Read}, Actor: mgr}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got := exec.GrantedPermissions()
	if len(got) != 1 || got[0].Permission.Name() != p.Crm.Leads.Read {
		t.Fatalf("grants after the replace = %+v, want only %s (the removed grant must be gone, not silently kept)", got, p.Crm.Leads.Read)
	}
	// and a real no-op still writes nothing
	if err := h.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: exec.ID(), OverridesVersion: w.ver(t, exec),
		GrantedNames: []string{p.Crm.Leads.Read, p.Crm.Leads.Read}, Actor: mgr}); err != nil {
		t.Fatalf("repeat: %v", err)
	}
}

// Authority is answered before an inactive role is reported (review G2j M3): a caller who may not
// touch the role learns nothing about its status.
func TestAssignUserRole_AuthorityIsAnsweredBeforeRoleInactive(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.handlers().assign
	senior := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(790)), TenantID: awTenant, Name: "Senior Gone", HierarchyLevel: 10, CreatedAt: testNow})
	exec := w.member(t)
	mgr := actorAs(t, w.member(t, w.manager).ID(), authority.RankManager, permission.IdentityPermissions.Crm.Leads.Read)
	err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: exec.ID(), RoleID: senior.ID(), Actor: mgr})
	if errors.Is(err, role.ErrInactive) || !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("a manager assigning an inactive role above their rank: %v, want ErrInsufficientRank (not role_inactive)", err)
	}
	if err := h.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: exec.ID(), RoleID: senior.ID(), Actor: w.adminActor(t)}); !errors.Is(err, role.ErrInactive) && !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("control: %v", err)
	}
}

// Hierarchy round 4, I2: every authority command decides with the actor
// re-read inside the locked transaction (authorityWriter.locked). A token can
// only lose authority relative to the stored facts, never gain it, and a
// change to someone's roles, overrides or status ends their old access token.

// freshCase runs one command as `actor` against a prepared target; changed
// reports whether the target recorded any change.
type freshCase struct {
	name string
	run  func(t *testing.T, w *authzWorld, actor authority.Actor) (changed func() bool, err error)
}

func freshCases() []freshCase {
	p := permission.IdentityPermissions
	return []freshCase{
		{"assign role", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			target := w.member(t)
			err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: a})
			return func() bool { return len(target.RoleAssignments()) > 0 }, err
		}},
		{"revoke role", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			target := w.member(t, w.exec)
			err := w.handlers().revoke.Handle(t.Context(), command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: a})
			return func() bool { return len(target.RoleAssignments()) == 0 }, err
		}},
		{"replace overrides", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			target := w.member(t, w.exec)
			err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target),
				GrantedNames: []string{p.Crm.Leads.Read}, Actor: a})
			return func() bool { return len(target.GrantedPermissions()) > 0 }, err
		}},
		{"deactivate", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			target := w.member(t, w.exec)
			err := w.handlers().deact.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: target.ID(), Reason: "fresh actor test", Actor: a})
			return func() bool { return target.Status() != membership.StatusActive }, err
		}},
		{"reactivate", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			target := w.memberSnap(t, membership.Snapshot{Status: membership.StatusLeft, RoleAssignments: []role.ID{w.exec.ID()}})
			err := w.handlers().react.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: target.ID(), Actor: a})
			return func() bool { return target.Status() == membership.StatusActive }, err
		}},
		{"assign manager", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			mgr, sub := w.member(t, w.manager), w.member(t, w.exec)
			err := w.handlers().setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub.ID(), ManagerID: mgr.ID(), Actor: a})
			return func() bool { return !sub.ReportsTo().IsZero() }, err
		}},
		{"remove manager", func(t *testing.T, w *authzWorld, a authority.Actor) (func() bool, error) {
			mgr := w.member(t, w.manager)
			sub := w.memberReporting(t, mgr.ID(), w.exec)
			err := w.handlers().clearMgr.Handle(t.Context(), command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: sub.ID(), Actor: a})
			return func() bool { return sub.ReportsTo().IsZero() }, err
		}},
	}
}

// adminMember is a stored Administrator (tenant.admin) the tokens below name.
func adminMember(t *testing.T, w *authzWorld, status membership.Status) *membership.Membership {
	t.Helper()
	return w.memberSnap(t, membership.Snapshot{Status: status, RoleAssignments: []role.ID{w.admin.ID()}})
}

// TestAuthorityCommands_FreshActorMatchesTheToken is the control: the token
// and the stored facts agree, so every command works.
func TestAuthorityCommands_FreshActorMatchesTheToken(t *testing.T) {
	t.Parallel()
	for _, c := range freshCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			changed, err := c.run(t, w, actorAs(t, adminMember(t, w, membership.StatusActive).ID(), authority.RankAdmin, tenantAdminEffective()...))
			if err != nil || !changed() {
				t.Fatalf("control: err = %v, changed = %v, want success", err, changed())
			}
		})
	}
}

// TestAuthorityCommands_ActorIsDecidedOnFreshFactsNotTheToken: the token says
// owner / admin with tenant.admin; the stored facts say otherwise. Each command
// must refuse and change nothing.
func TestAuthorityCommands_ActorIsDecidedOnFreshFactsNotTheToken(t *testing.T) {
	t.Parallel()
	tokenOwner := func(t *testing.T, id memberid.ID) authority.Actor {
		return actorAs(t, id, authority.RankOwner, tenantAdminEffective()...)
	}
	for who, mkActor := range map[string]func(t *testing.T, w *authzWorld) authority.Actor{
		"the acting member does not exist": func(t *testing.T, _ *authzWorld) authority.Actor {
			return tokenOwner(t, memberid.ID(awID(77777)))
		},
		"the acting member is inactive": func(t *testing.T, w *authzWorld) authority.Actor {
			return tokenOwner(t, adminMember(t, w, membership.StatusInactive).ID())
		},
		"the acting member lost every role": func(t *testing.T, w *authzWorld) authority.Actor {
			return tokenOwner(t, w.member(t).ID())
		},
		"an admin demoted to an executive": func(t *testing.T, w *authzWorld) authority.Actor {
			return actorAs(t, w.member(t, w.exec).ID(), authority.RankAdmin, tenantAdminEffective()...)
		},
	} {
		for _, c := range freshCases() {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				w := newAuthzWorld(t)
				changed, err := c.run(t, w, mkActor(t, w))
				if err == nil {
					t.Fatalf("the command succeeded for a stale actor")
				}
				if changed() {
					t.Errorf("the refused command changed the target")
				}
				if len(w.rotations) != 0 {
					t.Errorf("a refused command rotated stamps: %v", w.rotations)
				}
			})
		}
	}
}

// TestAuthorityCommands_ATokenNeverGainsAuthority: the stored facts are more
// senior than the token (a fresh promotion). The token's lower rank and
// narrower permissions still bind until the member refreshes.
func TestAuthorityCommands_ATokenNeverGainsAuthority(t *testing.T) {
	t.Parallel()
	for _, c := range freshCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			// Stored: Administrator with tenant.admin. Token: an executive with nothing.
			changed, err := c.run(t, w, actorAs(t, adminMember(t, w, membership.StatusActive).ID(), authority.RankUser))
			if err == nil || changed() {
				t.Fatalf("a token minted before a promotion gained authority: err = %v, changed = %v", err, changed())
			}
		})
	}
}

// TestReplaceOverrides_APermissionRevokedSinceTheTokenCannotBeConferred is the
// permission intersection: the token still lists identity.users.view, the stored
// roles and overrides no longer do.
func TestReplaceOverrides_APermissionRevokedSinceTheTokenCannotBeConferred(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	// A manager who may change overrides, holding identity.users.view only by an override that was then revoked.
	mgr := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID()},
		GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(p.Users.UpdatePermissions)}},
		RevokedPermissions: []*permission.Permission{permission.FromConstant(p.Users.View)}})
	target := w.member(t, w.exec)
	actor := actorAs(t, mgr.ID(), authority.RankManager, p.Users.UpdatePermissions, p.Users.View)
	err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target),
		GrantedNames: []string{p.Users.View}, Actor: actor})
	if !isErr(err, authority.ErrGrantExceedsAuthority) {
		t.Fatalf("err = %v, want ErrGrantExceedsAuthority", err)
	}
	// A permission the stored facts still grant is conferrable.
	if err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target),
		GrantedNames: []string{p.Crm.Leads.Read}, Actor: actorAs(t, mgr.ID(), authority.RankManager, p.Users.UpdatePermissions, p.Crm.Leads.Read)}); err != nil {
		t.Fatalf("conferring a held permission: %v", err)
	}
}

// TestAuthorityCommands_ExemptActorsNeedNoMembershipInTheTenant: super users and
// operators under the cross-tenant exemption have no membership in the tenant
// they act in; the fresh read does not apply to them.
func TestAuthorityCommands_ExemptActorsNeedNoMembershipInTheTenant(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	target := w.member(t)
	if err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: superActor(t)}); err != nil {
		t.Fatalf("super user: %v", err)
	}
	rank := authority.RankNone.Int()
	op, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9996)), TenantID: tenancy.ID(awID(9995)), Rank: &rank,
		IsPlatformOperator: true, EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage}})
	if err != nil {
		t.Fatal(err)
	}
	target2 := w.member(t)
	if err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target2.ID(), RoleID: w.exec.ID(), Actor: op}); err != nil {
		t.Fatalf("exempt operator in another tenant: %v", err)
	}
}

// TestAuthorityCommands_FreshReadHappensUnderTheLockAtTheOneClockReading: the
// fresh actor is loaded after the lock is taken and uses the command's clock.
func TestAuthorityCommands_FreshReadHappensUnderTheLockAtTheOneClockReading(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	reads := 0
	h := w.handlersAt(func() time.Time { reads++; return testNow })
	target := w.member(t)
	actor := actorAs(t, adminMember(t, w, membership.StatusActive).ID(), authority.RankAdmin, tenantAdminEffective()...)
	if err := h.assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: actor}); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Errorf("clock read %d times, want exactly 1", reads)
	}
	if w.lock.calls != 1 {
		t.Errorf("lock taken %d times, want 1", w.lock.calls)
	}
}

// ----- stamp rotation -------------------------------------------------------

// TestAuthorityCommands_RotateTheTargetsStampOnlyWhenSomethingChanged: role,
// override and status changes end the target's old token; an idempotent repeat,
// a manager change and a refused command rotate nothing.
func TestAuthorityCommands_RotateTheTargetsStampOnlyWhenSomethingChanged(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.handlers()
	ctx := t.Context()
	admin := actorAs(t, adminMember(t, w, membership.StatusActive).ID(), authority.RankAdmin, tenantAdminEffective()...)
	target := w.member(t)
	mgr := w.member(t, w.manager)
	step := func(name string, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(w.rotations, want) {
			t.Fatalf("%s: rotations = %v, want %v", name, w.rotations, want)
		}
		w.rotations = nil
		// The real repository drains the aggregate's events when it persists; the fake does not.
		target.PullEvents()
	}
	assign := command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: admin}
	step("assign", h.assign.Handle(ctx, assign), "role_assigned")
	step("assign again (idempotent)", h.assign.Handle(ctx, assign))
	step("overrides", h.override.Handle(ctx, command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target),
		GrantedNames: []string{permission.IdentityPermissions.Crm.Leads.Read}, Actor: admin}), "overrides_replaced")
	step("set manager", h.setMgr.Handle(ctx, command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: target.ID(), ManagerID: mgr.ID(), Actor: admin}))
	step("clear manager", h.clearMgr.Handle(ctx, command.RemoveUserManagerCommand{TenantID: awTenant, MembershipID: target.ID(), Actor: admin}))
	step("revoke", h.revoke.Handle(ctx, command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: admin}), "role_revoked")
	step("revoke again (idempotent)", h.revoke.Handle(ctx, command.RevokeUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: admin}))
	step("deactivate", h.deact.Handle(ctx, command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: target.ID(), Reason: "rotation test", Actor: admin}), "deactivated")
	step("deactivate again (idempotent)", h.deact.Handle(ctx, command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: target.ID(), Reason: "rotation test", Actor: admin}))
	// A reactivation replaces the credential (re-review 2 RR2-C1): the stamp rotates with the
	// issued password, not as a separate rotation (reactivate_user_credentials_test.go).
	step("reactivate", h.react.Handle(ctx, command.ReactivateUserCommand{TenantID: awTenant, MembershipID: target.ID(), Actor: admin}))
	if err := h.react.Handle(ctx, command.ReactivateUserCommand{TenantID: awTenant, MembershipID: target.ID(), Actor: admin}); !errors.Is(err, command.ErrMemberAlreadyActive) {
		t.Fatalf("reactivate again: %v, want ErrMemberAlreadyActive", err)
	}
	if len(w.rotations) != 0 {
		t.Fatalf("a refused reactivation rotated stamps: %v", w.rotations)
	}
}

// TestApprove_RotatesTheRequestersStamp: an approval writes an override, so the
// requester's old token must stop working.
func TestApprove_RotatesTheRequestersStamp(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	r := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	tlActor := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	if err := w.approveAs(tlActor, r); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if !slices.Equal(w.rotations, []string{"permission_approved"}) {
		t.Errorf("rotations = %v, want [permission_approved]", w.rotations)
	}
	w.rotations = nil
	// A denial writes no override and rotates nothing.
	if err := w.denyAs(tlActor, w.pending(t, c.exec, p.Crm.Leads.Read, 0)); err != nil {
		t.Fatalf("deny: %v", err)
	}
	if len(w.rotations) != 0 {
		t.Errorf("a denial rotated stamps: %v", w.rotations)
	}
}

// TestApprove_TheApproverIsReReadToo: a team lead demoted to an executive since
// the token was minted cannot approve.
func TestApprove_TheApproverIsReReadToo(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	r := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	demoted := w.member(t, w.exec)
	stale := actorAs(t, demoted.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	if err := w.approveAs(stale, r); err == nil {
		t.Fatal("a demoted approver approved")
	}
	if len(c.exec.GrantedPermissions()) != 0 || len(w.rotations) != 0 {
		t.Errorf("a refused approval changed state: grants %v, rotations %v", c.exec.GrantedPermissions(), w.rotations)
	}
}

func isErr(err, target error) bool { return errors.Is(err, target) }

// TestAssignRole_AnOwnerDemotedToManagerKeepsOnlyManagerRank: the token still
// says owner (rank 0); the stored facts say Sales Manager (rank 20). A role of
// level 10 is within the token's rank and outside the stored one.
func TestAssignRole_AnOwnerDemotedToManagerKeepsOnlyManagerRank(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	demoted := w.member(t, w.manager)
	target := w.member(t)
	stale := actorAs(t, demoted.ID(), authority.RankOwner, tenantAdminEffective()...)
	err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.admin.ID(), Actor: stale})
	if !isErr(err, authority.ErrInsufficientRank) {
		t.Fatalf("err = %v, want ErrInsufficientRank", err)
	}
	if len(target.RoleAssignments()) != 0 {
		t.Error("the refused assignment changed the target")
	}
}

// ----- profile edits of other members ---------------------------------------

// Editing ANOTHER member's profile is an authority decision (MayActOn); editing
// one's own is unchanged.
func TestUpdateUserProfile_OtherMembersAreRankGated(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	edit := func(actor authority.Actor, target *membership.Membership) error {
		return command.NewUpdateUserProfileHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, awClock).Handle(t.Context(),
			command.UpdateUserProfileCommand{TenantID: awTenant, MembershipID: target.ID(), Designation: "edited", Actor: actor})
	}
	hr := w.member(t, w.manager) // identity.users.update by role or override, rank 20
	hrActor := actorAs(t, hr.ID(), authority.RankManager, permission.IdentityPermissions.Users.Update)
	owner := w.member(t, w.owner)
	admin := w.member(t, w.admin)
	peer := w.member(t, w.manager)
	exec := w.member(t, w.exec)

	for name, target := range map[string]*membership.Membership{"an owner": owner, "an Administrator": admin, "a peer manager": peer} {
		if err := edit(hrActor, target); !isErr(err, authority.ErrInsufficientRank) {
			t.Errorf("a manager edits %s's profile: %v, want ErrInsufficientRank", name, err)
		}
		if target.Designation() == "edited" {
			t.Errorf("the refused edit of %s's profile was written", name)
		}
	}
	if err := edit(hrActor, exec); err != nil || exec.Designation() != "edited" {
		t.Errorf("a manager edits an executive's profile: %v (designation %q), want allowed", err, exec.Designation())
	}
	// Self-edit is unchanged, for any rank.
	self := w.member(t, w.exec)
	if err := edit(actorAs(t, self.ID(), authority.RankUser), self); err != nil || self.Designation() != "edited" {
		t.Errorf("an executive edits their own profile: %v", err)
	}
	// The edit runs under the tenant lock and re-reads the acting member.
	if w.lock.calls == 0 {
		t.Error("profile edits do not take the tenant authority lock")
	}
	gone := actorAs(t, memberid.ID(awID(88888)), authority.RankOwner, tenantAdminEffective()...)
	if err := edit(gone, exec); !isErr(err, authority.ErrNoAuthority) {
		t.Errorf("a stale actor edits a profile: %v, want ErrNoAuthority", err)
	}
	if err := edit(authority.Actor{}, exec); !isErr(err, authority.ErrNoAuthority) {
		t.Errorf("zero actor: %v, want ErrNoAuthority", err)
	}
	if len(w.rotations) != 0 {
		t.Errorf("a profile edit rotated stamps: %v", w.rotations)
	}
}

// ----- AssignUserManager: authority is decided before eligibility ------------

// A caller who may not act on the subordinate must not learn anything about the
// manager or the reporting chain: they get the authority answer, not
// manager_not_eligible.
func TestAssignUserManager_AuthorityIsDecidedBeforeEligibility(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.handlers().setMgr
	mgrActorMember := w.member(t, w.manager)
	actor := actorAs(t, mgrActorMember.ID(), authority.RankManager, tenantAdminEffective()...)
	admin := w.member(t, w.admin) // the actor does not outrank an Administrator
	reportsToAdmin := w.memberReporting(t, admin.ID(), w.exec)

	for name, mgrID := range map[string]memberid.ID{
		"the manager does not exist":        memberid.ID(awID(99999)),
		"the manager would form a cycle":    reportsToAdmin.ID(), // reports to admin, so admin -> reportsToAdmin closes a loop
		"the manager is less senior (rank)": w.member(t, w.exec).ID(),
	} {
		err := h.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: admin.ID(), ManagerID: mgrID, Actor: actor})
		if !isErr(err, authority.ErrInsufficientRank) {
			t.Errorf("%s: %v, want ErrInsufficientRank (authority first)", name, err)
		}
		if isErr(err, authority.ErrManagerNotEligible) {
			t.Errorf("%s: the answer leaks eligibility information: %v", name, err)
		}
	}
	// An authorised caller still gets the eligibility answers.
	owner := actorAs(t, w.member(t, w.owner).ID(), authority.RankOwner, tenantAdminEffective()...)
	sub := w.member(t, w.exec)
	if err := h.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub.ID(), ManagerID: memberid.ID(awID(99999)), Actor: owner}); !isErr(err, authority.ErrManagerNotEligible) {
		t.Errorf("authorised caller, missing manager: %v, want ErrManagerNotEligible", err)
	}
	if err := h.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: admin.ID(), ManagerID: reportsToAdmin.ID(), Actor: owner}); !isErr(err, authority.ErrManagerNotEligible) {
		t.Errorf("authorised caller, cycle: %v, want ErrManagerNotEligible", err)
	}
}

// A legitimate reporting chain of several levels is accepted; only a chain
// deeper than the walk bound is refused.
func TestAssignUserManager_LongChainsAreAcceptedUpToTheBound(t *testing.T) {
	t.Parallel()
	owner := func(w *authzWorld) authority.Actor {
		return actorAs(t, w.member(t, w.owner).ID(), authority.RankOwner, tenantAdminEffective()...)
	}
	for _, depth := range []int{1, 3, 5, 20, 63} {
		w := newAuthzWorld(t)
		// top <- ... <- manager at the bottom of a chain of `depth` links, all admin-or-above ranks.
		cur := w.member(t, w.admin)
		for range depth {
			cur = w.memberReporting(t, cur.ID(), w.manager)
		}
		sub := w.member(t, w.exec)
		if err := w.handlers().setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub.ID(), ManagerID: cur.ID(), Actor: owner(w)}); err != nil {
			t.Errorf("chain of %d levels above the manager: %v, want accepted", depth, err)
		}
		if sub.ReportsTo() != cur.ID() {
			t.Errorf("chain of %d levels: reports_to = %q, want %q", depth, sub.ReportsTo(), cur.ID())
		}
	}
	w := newAuthzWorld(t)
	cur := w.member(t, w.admin)
	for range 64 {
		cur = w.memberReporting(t, cur.ID(), w.manager)
	}
	sub := w.member(t, w.exec)
	if err := w.handlers().setMgr.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub.ID(), ManagerID: cur.ID(), Actor: owner(w)}); !isErr(err, authority.ErrManagerNotEligible) {
		t.Errorf("a chain of 64 links above the manager (the walk bound): %v, want ErrManagerNotEligible", err)
	}
}

// TestAuthorityCommands_ASuperUserInTheirOwnTenantIsReRead: a super user acting in
// the tenant their membership lives in (the platform tenant) is decided on the
// stored membership like everyone else: the super-admin role must still be held,
// and the membership active. Acting in another tenant stays bounded by the stamp
// (TestAuthorityCommands_ExemptActorsNeedNoMembershipInTheTenant).
func TestAuthorityCommands_ASuperUserInTheirOwnTenantIsReRead(t *testing.T) {
	t.Parallel()
	superToken := func(t *testing.T, id memberid.ID) authority.Actor {
		r := authority.RankOwner.Int()
		a, err := authority.NewActor(authority.ActorInput{MembershipID: id, TenantID: awTenant, Rank: &r, IsSuperUser: true})
		if err != nil {
			t.Fatalf("NewActor: %v", err)
		}
		return a
	}
	setup := func(t *testing.T) (*authzWorld, *role.Role) {
		w := newAuthzWorld(t)
		return w, w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(60)), TenantID: awTenant, Name: "Super Admin", IsSystemDefault: true, IsSuperAdmin: true,
			HierarchyLevel: role.HierarchyLevelOwner, CreatedAt: testNow, IsActive: true})
	}
	for name, c := range map[string]struct {
		member func(w *authzWorld, super *role.Role) *membership.Membership
		ok     bool
	}{
		"still holds the super-admin role": {func(w *authzWorld, super *role.Role) *membership.Membership {
			return w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{super.ID()}})
		}, true},
		"the super-admin role was removed": {func(w *authzWorld, _ *role.Role) *membership.Membership { return w.member(t, w.exec) }, false},
		"the membership is inactive": {func(w *authzWorld, super *role.Role) *membership.Membership {
			return w.memberSnap(t, membership.Snapshot{Status: membership.StatusInactive, RoleAssignments: []role.ID{super.ID()}})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, super := setup(t)
			actor := superToken(t, c.member(w, super).ID())
			target := w.member(t)
			err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: w.exec.ID(), Actor: actor})
			if c.ok && err != nil {
				t.Fatalf("a super admin acting in their own tenant: %v", err)
			}
			if !c.ok && !isErr(err, authority.ErrNoAuthority) {
				t.Fatalf("err = %v, want ErrNoAuthority", err)
			}
			if !c.ok && len(target.RoleAssignments()) != 0 {
				t.Error("the refused command changed the target")
			}
		})
	}
}

// TestViewPermissionRequest_TheViewerIsReReadToo: the single-request view decides
// on the stored facts like approve and the queue. A team lead demoted to an
// executive since the token was minted no longer sees their ex-report's request,
// and a requester who was deactivated no longer sees their own.
func TestViewPermissionRequest_TheViewerIsReReadToo(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	r := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	view := func(a authority.Actor) error {
		return w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: r.ID(), Actor: a})
	}
	if err := view(actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve)); err != nil {
		t.Fatalf("control: the team lead sees their report's request: %v", err)
	}
	if err := view(actorAs(t, c.exec.ID(), authority.RankUser)); err != nil {
		t.Fatalf("control: the requester sees their own request: %v", err)
	}
	// A team lead demoted to an executive since the token was minted, still the requester's manager on record.
	demoted := w.member(t, w.exec)
	reportOfDemoted := w.memberReporting(t, demoted.ID(), w.exec)
	r3 := w.pending(t, reportOfDemoted, p.Crm.Leads.Read, 0)
	stale := actorAs(t, demoted.ID(), authority.RankTeamLead, p.Roles.Approve)
	if err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: r3.ID(), Actor: stale}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("a demoted viewer: err = %v, want not found", err)
	}
	gone := w.memberSnap(t, membership.Snapshot{Status: membership.StatusLeft, LeftAt: testNow, RoleAssignments: []role.ID{w.exec.ID()}})
	r2 := w.pending(t, gone, p.Crm.Leads.Read, 0)
	if err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: r2.ID(), Actor: actorAs(t, gone.ID(), authority.RankUser)}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("a deactivated requester viewing their own request: err = %v, want not found", err)
	}
}

// TestReplaceOverrides_AnUnchangedSaveWritesNothingAndRotatesNothing: the same
// overrides again (in any order) leave the member untouched and do not rotate their security stamp; a real change still rotates once.
func TestReplaceOverrides_AnUnchangedSaveWritesNothingAndRotatesNothing(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	admin := adminMember(t, w, membership.StatusActive)
	actor := actorAs(t, admin.ID(), authority.RankAdmin, tenantAdminEffective()...)
	target := w.member(t, w.exec)
	save := func(granted, revoked []string) error {
		return w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: target.ID(), OverridesVersion: w.ver(t, target),
			GrantedNames: granted, RevokedNames: revoked, Actor: actor})
	}
	if err := save([]string{p.Crm.Leads.Read, p.Crm.Leads.Assign}, []string{p.Inventory.Stock.Read}); err != nil {
		t.Fatalf("first save: %v", err)
	}
	if len(w.rotations) != 1 {
		t.Fatalf("a real change rotated %d times, want 1", len(w.rotations))
	}
	for _, again := range [][2][]string{
		{{p.Crm.Leads.Read, p.Crm.Leads.Assign}, {p.Inventory.Stock.Read}},
		{{p.Crm.Leads.Assign, p.Crm.Leads.Read}, {p.Inventory.Stock.Read}}, // other order
	} {
		if err := save(again[0], again[1]); err != nil {
			t.Fatalf("repeat save: %v", err)
		}
		if len(w.rotations) != 1 {
			t.Fatalf("an unchanged save rotated the stamp (%d rotations)", len(w.rotations))
		}
	}
	if err := save([]string{p.Crm.Leads.Read}, []string{p.Inventory.Stock.Read}); err != nil || len(w.rotations) != 2 {
		t.Fatalf("a real change: err %v, rotations %d, want 2", err, len(w.rotations))
	}
	// An empty change on an empty member is a no-op as well.
	fresh := w.member(t, w.exec)
	if err := w.handlers().override.Handle(t.Context(), command.ReplaceUserPermissionOverridesCommand{TenantID: awTenant, MembershipID: fresh.ID(), OverridesVersion: w.ver(t, fresh), Actor: actor}); err != nil || len(w.rotations) != 2 {
		t.Fatalf("empty save on an empty member: err %v, rotations %d, want no rotation", err, len(w.rotations))
	}
}

// A permission held through an INACTIVE role is not a durable hold (review G2j S1): an inactive role
// confers nothing, so an actor who holds X only through a time-bound override (plus an inactive role
// that also carries X) cannot confer X by assigning a role. With the same role ACTIVE the hold is durable
// and the assignment goes through, so the filter in freshActor is what this pins.
func TestAssignRole_AnInactiveRoleIsNotADurableHold(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	for name, c := range map[string]struct {
		carrierActive bool
		wantErr       error
	}{
		"the carrier role is active: X is held durably through it":                {true, nil},
		"the carrier role is inactive: X is held only until the override expires": {false, authority.ErrGrantExceedsAuthority},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			w.next++
			carrier := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(w.next + 2000)), TenantID: awTenant, Name: "Carries X", HierarchyLevel: 45, CreatedAt: testNow, IsActive: c.carrierActive}, x)
			actorM := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID(), carrier.ID()},
				GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: testNow.Add(time.Hour)}}})
			actor := actorAs(t, actorM.ID(), authority.RankManager, p.Roles.Assign, x)
			giver := w.customRole(t, "Gives X", 50, x)
			target := w.member(t, w.exec)

			err := w.handlers().assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: target.ID(), RoleID: giver.ID(), Actor: actor})
			if c.wantErr == nil && err != nil {
				t.Fatalf("assign with a durable hold: %v", err)
			}
			if c.wantErr != nil && !errors.Is(err, c.wantErr) {
				t.Fatalf("assign: %v, want %v", err, c.wantErr)
			}
		})
	}
}

// login_enumeration_test.go — ADR 0068 D12: a failed login must not reveal
// whether the email has an account. Every branch without a usable account runs
// a phantom lockout counter with the real thresholds, and the locked branch
// costs the same as a wrong password. Timing parity is asserted structurally
// (number and target of argon2 verifies), never against a wall-clock threshold.

// fakePhantomLockout mirrors the Postgres statement's policy (the same one the
// Person aggregate applies): the count restarts when the previous failure is older
// than the window, a lock in force is kept, reaching person.MaxFailedLogins locks
// for person.LockoutDuration. It counts every call it receives and records the
// addresses it was asked about.
type fakePhantomLockout struct {
	mu        sync.Mutex
	rows      map[string]*phantomRow
	calls     int
	registers int
	seen      []string
}

type phantomRow struct {
	count       int
	lastFailed  time.Time
	lockedUntil time.Time
}

func newFakePhantomLockout() *fakePhantomLockout {
	return &fakePhantomLockout{rows: map[string]*phantomRow{}}
}

func (f *fakePhantomLockout) LockedUntil(_ context.Context, e email.Address, now time.Time) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.seen = append(f.seen, e.String())
	if r := f.rows[e.String()]; r != nil && now.Before(r.lockedUntil) {
		return r.lockedUntil, nil
	}
	return time.Time{}, nil
}

func (f *fakePhantomLockout) RegisterFailure(_ context.Context, e email.Address, _ login.LockoutPolicy, now time.Time) (person.LockoutOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.registers++
	f.seen = append(f.seen, e.String())
	r := f.rows[e.String()]
	if r == nil {
		r = &phantomRow{}
		f.rows[e.String()] = r
	}
	elapsed := !r.lastFailed.IsZero() && now.Sub(r.lastFailed) > person.LockoutWindow
	if elapsed {
		r.count = 0
	}
	r.count++
	r.lastFailed = now
	stillLocked := now.Before(r.lockedUntil)
	switch {
	case stillLocked:
	case r.count >= person.MaxFailedLogins:
		r.lockedUntil = now.Add(person.LockoutDuration)
	case elapsed:
		r.lockedUntil = time.Time{}
	}
	return person.LockoutOutcome{FailedCount: r.count, LockedUntil: r.lockedUntil, JustLocked: !stillLocked && now.Before(r.lockedUntil)}, nil
}

func (f *fakePhantomLockout) registerCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registers
}

func (f *fakePhantomLockout) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type outcome string

const (
	outcomeInvalid outcome = "invalid_credentials"
	outcomeLocked  outcome = "locked"
)

func classify(t *testing.T, err error) outcome {
	t.Helper()
	switch {
	case errors.Is(err, command.ErrAccountLocked):
		if command.LockedUntilFromError(err).IsZero() {
			t.Fatal("locked outcome without a LockedUntil (Retry-After would be blank)")
		}
		return outcomeLocked
	case errors.Is(err, command.ErrInvalidCredentials):
		return outcomeInvalid
	default:
		t.Fatalf("unexpected error %v", err)
		return ""
	}
}

// attempts sends n wrong-password logins for addr and returns each outcome.
func attempts(t *testing.T, h command.LoginHandler, addr email.Address, n int) []outcome {
	t.Helper()
	out := make([]outcome, 0, n)
	for range n {
		_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-password"})
		out = append(out, classify(t, err))
	}
	return out
}

// lockoutSurface is the sequence every branch must produce: invalid for
// attempts 1..MaxFailedLogins-1, locked from the MaxFailedLogins-th on.
func lockoutSurface() []outcome {
	out := make([]outcome, 0, person.MaxFailedLogins+1)
	for range person.MaxFailedLogins - 1 {
		out = append(out, outcomeInvalid)
	}
	return append(out, outcomeLocked, outcomeLocked)
}

func equalOutcomes(a, b []outcome) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func routerFor(p *person.Person, m *membership.Membership) *fakeAuthRouter {
	return &fakeAuthRouter{byEmail: map[email.Address]struct {
		p *person.Person
		m *membership.Membership
	}{p.Email(): {p: p, m: m}}}
}

func someMembership(t *testing.T, p *person.Person) *membership.Membership {
	t.Helper()
	return activeMembership(t, p, newTenantWithSlug(t, "acme"))
}

func TestLogin_UnknownEmail_LocksOnTheSameScheduleAsARealAccount(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("nobody-here@flow.test")
	h := loginHandlerForFailurePaths(t, &fakeAuthRouter{}, persontestRepo(t))
	got := attempts(t, h, addr, person.MaxFailedLogins+1)
	if want := lockoutSurface(); !equalOutcomes(got, want) {
		t.Fatalf("unknown email: %v, want %v", got, want)
	}
	// A different unknown email has its own counter.
	other, _ := email.New("someone-else@flow.test")
	if got := attempts(t, h, other, 1); got[0] != outcomeInvalid {
		t.Fatalf("a fresh unknown email answered %v", got[0])
	}
}

func TestLogin_RealAccountWrongPassword_HasTheSameSurfaceAsUnknownEmail(t *testing.T) {
	t.Parallel()
	for name, withMembership := range map[string]bool{"active membership": true, "no active membership": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newTestPerson(t)
			router := routerFor(p, nil)
			if withMembership {
				router, _ = memberRouter(t, p, "the-real-password")
			}
			h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
			got := attempts(t, h, p.Email(), person.MaxFailedLogins+1)
			if want := lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("real account: %v, want the unknown-email schedule %v", got, want)
			}
		})
	}
}

// Web contract A-3: every refusal that answers 401 says how many tries are left
// before the pause, and the countdown is the same on every branch (a real account,
// a terminal person, an address with no account), so the number tells a stranger
// nothing about whether the account exists.
func TestLogin_AttemptsLeft_IsTheSameCountdownOnEveryBranch(t *testing.T) {
	t.Parallel()
	want := make([]int, 0, person.MaxFailedLogins-1)
	for n := person.MaxFailedLogins - 1; n >= 1; n-- {
		want = append(want, n)
	}
	// countdown sends MaxFailedLogins-1 attempts; when right is set, the 4th carries the
	// right password (review RG1-C1: for a person who may not sign in it must count like
	// a wrong one and leave the countdown unbroken).
	countdown := func(t *testing.T, h command.LoginHandler, addr email.Address, right ...string) []int {
		t.Helper()
		got := make([]int, 0, len(want))
		for i := range person.MaxFailedLogins - 1 {
			password := "WRONG-password"
			if len(right) > 0 && i == 3 {
				password = right[0]
			}
			_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: password})
			left, ok := command.AttemptsLeftFromError(err)
			if !ok || !errors.Is(err, command.ErrInvalidCredentials) {
				t.Fatalf("err = %v, want ErrInvalidCredentials carrying the tries left", err)
			}
			got = append(got, left)
		}
		return got
	}
	unknown, _ := email.New("nobody-here@flow.test")
	active := newTestPerson(t)
	noMembership := newTestPerson(t)
	for name, run := range map[string]func(*testing.T) []int{
		"unknown email": func(t *testing.T) []int {
			return countdown(t, loginHandlerForFailurePaths(t, &fakeAuthRouter{}, persontestRepo(t)), unknown)
		},
		"real account": func(t *testing.T) []int {
			router, _ := memberRouter(t, active, "the-real-password")
			return countdown(t, loginHandlerForFailurePaths(t, router, seedPersonRepo(t, active)), active.Email())
		},
		"no active membership": func(t *testing.T) []int {
			return countdown(t, loginHandlerForFailurePaths(t, routerFor(noMembership, nil), seedPersonRepo(t, noMembership)), noMembership.Email())
		},
		"no active membership, right password on the 4th try": func(t *testing.T) []int {
			p := newTestPerson(t)
			return countdown(t, loginHandlerForFailurePaths(t, leftRouter(t, p, "the-real-password"), seedPersonRepo(t, p)), p.Email(), "the-real-password")
		},
		"deactivated": func(t *testing.T) []int {
			p := newPersonInactive(t)
			return countdown(t, loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p)), p.Email())
		},
		"globally suspended": func(t *testing.T) []int {
			p := newPersonSuspended(t)
			return countdown(t, loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p)), p.Email())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := run(t); !slices.Equal(got, want) {
				t.Fatalf("tries left after each refusal = %v, want %v", got, want)
			}
		})
	}
}

// Review RG1-C1: a person who may sign in but has no active membership must not learn
// whether a password was right. The right password counts like a wrong one (no reset of
// the counter), so the countdown runs on unbroken, and on the attempt that crosses the
// threshold a right password answers exactly what a wrong one does: 423 with the same
// lock end.
func TestLogin_NoActiveMembership_RightPasswordCountsLikeAWrongOne(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	answer := func(t *testing.T, h command.LoginHandler, addr email.Address, password string) (outcome, int, time.Time) {
		t.Helper()
		_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: password})
		o := classify(t, err)
		left, _ := command.AttemptsLeftFromError(err)
		return o, left, command.LockedUntilFromError(err)
	}
	t.Run("countdown never resets", func(t *testing.T) {
		t.Parallel()
		p := newTestPerson(t)
		phantom := newFakePhantomLockout()
		h := loginHandlerWithPhantom(t, leftRouter(t, p, plain), seedPersonRepo(t, p), phantom)
		got := make([]int, 0, 5)
		for _, pw := range []string{"WRONG-1", "WRONG-2", "WRONG-3", plain, "WRONG-4"} {
			o, left, _ := answer(t, h, p.Email(), pw)
			if o != outcomeInvalid {
				t.Fatalf("password %q answered %v, want invalid_credentials", pw, o)
			}
			got = append(got, left)
		}
		if want := []int{9, 8, 7, 6, 5}; !slices.Equal(got, want) {
			t.Fatalf("tries left = %v, want %v (a right password must not reset the count)", got, want)
		}
		if phantom.registerCount() != 5 {
			t.Fatalf("registered attempts = %d, want 5", phantom.registerCount())
		}
	})
	t.Run("the threshold attempt answers the same for right and wrong", func(t *testing.T) {
		t.Parallel()
		tenth := func(t *testing.T, password string) (outcome, time.Time) {
			p := newTestPerson(t)
			h := loginHandlerForFailurePaths(t, leftRouter(t, p, plain), seedPersonRepo(t, p))
			attempts(t, h, p.Email(), person.MaxFailedLogins-1)
			o, _, until := answer(t, h, p.Email(), password)
			return o, until
		}
		wrongO, wrongUntil := tenth(t, "WRONG-password")
		rightO, rightUntil := tenth(t, plain)
		if wrongO != outcomeLocked || rightO != wrongO || !rightUntil.Equal(wrongUntil) {
			t.Fatalf("10th try: right = (%v, %v), wrong = (%v, %v), want both locked with one lock end",
				rightO, rightUntil, wrongO, wrongUntil)
		}
	})
}

func TestLogin_InactiveAndSuspendedPersons_LockLikeAnUnknownEmail(t *testing.T) {
	t.Parallel()
	for name, mk := range map[string]func(*testing.T) *person.Person{
		"inactive":  newPersonInactive,
		"suspended": newPersonSuspended,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := mk(t)
			h := loginHandlerForFailurePaths(t, routerFor(p, nil), seedPersonRepo(t, p))
			if got, want := attempts(t, h, p.Email(), person.MaxFailedLogins+1), lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("%s: %v, want %v", name, got, want)
			}
		})
	}
}

// A person who was locked before being deactivated must not answer 423 on the
// first attempt: that is the one signal an unknown email never produces.
func TestLogin_InactivePersonWithALeftoverRealLock_AnswersLikeAnUnknownEmail(t *testing.T) {
	t.Parallel()
	p := newPersonInactive(t)
	router, l := lockedRouter(t, p, "the-real-password")
	if !l.IsLocked(testNow) {
		t.Fatal("setup: the deactivated person's login is not locked")
	}
	h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
	if got := attempts(t, h, p.Email(), 1); got[0] != outcomeInvalid {
		t.Fatalf("first attempt on a deactivated, formerly locked account: %v, want invalid_credentials", got[0])
	}
}

// Fix round 12 (item 2) changed this deliberately: every attempt registers
// atomically BEFORE its password is checked, the locked ones included (the phantom
// counter does exactly the same, so the two stay one shape). What must never move
// is the LOCK: it is not extended and a correct password does not clear it.
func TestLogin_LockedRealAccount_CorrectPasswordStaysLocked_LockNeverMoves(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	p := newTestPerson(t)
	router, locked := lockedRouter(t, p, plain)
	before, until := locked.FailedLoginCount(), locked.LockedUntil()
	h := loginHandlerForFailurePaths(t, router, seedPersonRepo(t, p))
	_, err := h.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain})
	if classify(t, err) != outcomeLocked {
		t.Fatalf("got %v, want locked", err)
	}
	after := loginOf(t, router.credentials(), locked.MembershipID())
	if !after.LockedUntil().Equal(until) || !after.IsLocked(testNow) {
		t.Fatalf("a locked attempt moved the lock: lockedUntil %v -> %v", until, after.LockedUntil())
	}
	if after.FailedLoginCount() != before+1 {
		t.Fatalf("a locked attempt registered %d attempts, want exactly one (%d -> %d)",
			after.FailedLoginCount()-before, before, after.FailedLoginCount())
	}
}

func TestLogin_RealAccounts_NeverTouchThePhantomCounter(t *testing.T) {
	t.Parallel()
	p := newTestPerson(t)
	phantom := newFakePhantomLockout()
	router, _ := memberRouter(t, p, "the-real-password")
	h := loginHandlerWithPhantom(t, router, seedPersonRepo(t, p), phantom)
	attempts(t, h, p.Email(), person.MaxFailedLogins+1)
	if n := phantom.callCount(); n != 0 {
		t.Fatalf("the phantom counter was consulted %d times for a real account", n)
	}
}

// Timing parity by structure: every failure branch costs exactly the verify floor
// ([command.SignInVerifyFloor] argon2 verifies, ADR 0079 owner ruling 2026-12-14), and
// only the wrong-password branches verify against the real hash.
func TestLogin_EveryFailureBranchRunsTheVerifyFloor_RealHashOnlyForWrongPasswords(t *testing.T) {
	t.Parallel()
	const plain = "the-real-password"
	type rig struct {
		router command.AuthRouter
		repo   person.Repository
		p      *person.Person // nil = unknown email
		hash   string         // the real hash of the person's login ("" = none)
		warmup int            // failed attempts to send first (reaches the phantom lock)
	}
	realAccount := func(t *testing.T, p *person.Person, m *membership.Membership) rig {
		router := routerFor(p, m)
		r := rig{router: router, repo: seedPersonRepo(t, p), p: p}
		if m != nil {
			r.hash = router.givePassword(t, m, plain).PasswordHash().String()
		}
		return r
	}
	for _, b := range []struct {
		name     string
		build    func(t *testing.T) rig
		password string
		realHash bool // the single verify targets the Person's real hash
	}{
		{"wrong password", func(t *testing.T) rig {
			p := newTestPerson(t)
			return realAccount(t, p, someMembership(t, p))
		}, "WRONG", true},
		{"locked real account, correct password", func(t *testing.T) rig {
			p := newTestPerson(t)
			m := someMembership(t, p)
			r := realAccount(t, p, m)
			failLogin(t, r.router.(*fakeAuthRouter).credentials(), m, person.MaxFailedLogins)
			return r
		}, plain, false},
		{"locked real account, wrong password", func(t *testing.T) rig {
			p := newTestPerson(t)
			m := someMembership(t, p)
			r := realAccount(t, p, m)
			failLogin(t, r.router.(*fakeAuthRouter).credentials(), m, person.MaxFailedLogins)
			return r
		}, "WRONG", false},
		// ADR 0079 amendment: a password is a membership's login's, so a person with no current
		// membership has none to check: the dummy.
		{"no current membership, wrong password", func(t *testing.T) rig {
			return realAccount(t, newTestPerson(t), nil)
		}, "WRONG", false},
		// A terminal person's attempt verifies against the REAL hash (web contract A-2: a
		// correct password is answered ErrAccountSuspended): still the floor, same cost.
		{"inactive", func(t *testing.T) rig {
			p := newPersonInactive(t)
			return realAccount(t, p, someMembership(t, p))
		}, plain, true},
		{"globally suspended", func(t *testing.T) rig {
			p := newPersonSuspended(t)
			return realAccount(t, p, someMembership(t, p))
		}, plain, true},
		{"unknown email", func(t *testing.T) rig {
			return rig{router: &fakeAuthRouter{}, repo: persontestRepo(t)}
		}, plain, false},
		{"unknown email, already phantom-locked", func(t *testing.T) rig {
			return rig{router: &fakeAuthRouter{}, repo: persontestRepo(t), warmup: person.MaxFailedLogins}
		}, plain, false},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			r := b.build(t)
			addr, _ := email.New("nobody-here@flow.test")
			if r.p != nil {
				addr = r.p.Email()
			}
			var targets []string
			h := loginHandlerForFailurePaths(t, r.router, r.repo).WithPasswordVerifier(func(pw, enc string) error {
				targets = append(targets, enc)
				return argon2.Verify(pw, enc)
			})
			attempts(t, h, addr, r.warmup)
			targets = nil
			if _, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: b.password}); err == nil {
				t.Fatal("login unexpectedly succeeded")
			}
			if len(targets) != command.SignInVerifyFloor {
				t.Fatalf("%d password verifies, want exactly %d (timing parity)", len(targets), command.SignInVerifyFloor)
			}
			if usedReal := r.hash != "" && slices.Contains(targets, r.hash); usedReal != b.realHash {
				t.Fatalf("verify against the real hash = %v, want %v", usedReal, b.realHash)
			}
		})
	}
}

// An address with no account answers, locks and costs the same whatever device token it carries (a token
// signed for that very address included: a valid token proves nothing about an account), and no browser row
// is ever written for it: the phantom counter is the only counter it touches.
func TestLogin_UnknownAddressWithAnyDeviceTokenIsTheUnknownAddressSchedule(t *testing.T) {
	t.Parallel()
	for name, mint := range map[string]func(r knownRig, addr email.Address) command.DeviceToken{
		"none": func(knownRig, email.Address) command.DeviceToken { return "" },
		"signed for the address": func(r knownRig, addr email.Address) command.DeviceToken {
			return command.DeviceToken(r.issuer.IssueDeviceToken(addr, mustDeviceID(t)))
		},
		"malformed": func(knownRig, email.Address) command.DeviceToken { return "v1.a.b.c" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newKnownRig(t)
			addr, _ := email.New("nobody-" + strings.ReplaceAll(name, " ", "-") + "@flow.test")
			token := mint(r, addr)
			spy := &verifySpy{}
			h := r.handler.WithPasswordVerifier(spy.verify)
			var got []outcome
			for range person.MaxFailedLogins + 1 {
				_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "WRONG-password", DeviceToken: token})
				got = append(got, classify(t, err))
			}
			if want := lockoutSurface(); !equalOutcomes(got, want) {
				t.Fatalf("%v, want the unknown-email schedule %v", got, want)
			}
			if n := len(spy.snapshot()); n != person.MaxFailedLogins+1 {
				t.Fatalf("%d verifies, want one per attempt", n)
			}
			if r.devices.Calls() != 0 || r.devices.Rows() != 0 {
				t.Fatalf("an address with no account touched a browser row (%d statements, %d rows)", r.devices.Calls(), r.devices.Rows())
			}
		})
	}
}

// submitterActor is a valid, non-impersonating actor for the submit tests.
func submitterActor(t *testing.T) authority.Actor {
	t.Helper()
	return actorAs(t, memberid.ID(awID(9001)), authority.RankUser, permission.IdentityPermissions.Meta.RequestPermissionElevation)
}

// prWorld is an authzWorld plus a permission-request store and the three
// approval handlers over it.
type prWorld struct {
	*authzWorld
	reqs    *permissionrequesttest.FakeRepository
	approve command.ApprovePermissionRequestHandler
	deny    command.DenyPermissionRequestHandler
	view    command.AuthorizePermissionRequestViewHandler
	queue   command.ListDecidablePermissionRequestsHandler
	nextReq int
	t       *testing.T
}

func newPRWorld(t *testing.T) *prWorld {
	t.Helper()
	w := &prWorld{authzWorld: newAuthzWorld(t), reqs: permissionrequesttest.NewFakeRepository(), t: t}
	l, p := command.AuthorityLocker(w.lock), anyPersons{}
	w.approve = command.NewApprovePermissionRequestHandler(fakeUoW{}, l, w.reqs, w.members, w.roles, p, w.recordingLogins(), testNewStamp, awClock, func() uuid.UUID { return uuid.MustParse(awID(7000)) })
	w.deny = command.NewDenyPermissionRequestHandler(fakeUoW{}, l, w.reqs, w.members, w.roles, p, awClock)
	w.view = command.NewAuthorizePermissionRequestViewHandler(fakeUoW{}, w.reqs, w.members, w.roles, p, awClock)
	w.reqs.ManagerLookup(func(id memberid.ID) memberid.ID {
		m, err := w.members.GetByID(t.Context(), awTenant, id)
		if err != nil {
			return ""
		}
		return m.ReportsTo()
	})
	w.reqs.RankLookup(func(id memberid.ID) int {
		m, err := w.members.GetByID(t.Context(), awTenant, id)
		if err != nil {
			return authority.RankNone.Int()
		}
		roles, err := w.roles.GetByIDsIncludingInactive(t.Context(), awTenant, m.RoleAssignments())
		if err != nil {
			return authority.RankNone.Int()
		}
		return authority.RankOf(roles).Int()
	})
	w.queue = command.NewListDecidablePermissionRequestsHandler(fakeUoW{}, w.reqs, w.members, w.roles, p, awClock)
	return w
}

// pending files a pending request for requester (7 days unless days > 0).
func (w *prWorld) pending(t *testing.T, requester *membership.Membership, perm string, days int) *permissionrequest.Request {
	t.Helper()
	w.nextReq++
	if days == 0 {
		days = 7
	}
	r, err := permissionrequest.New(permissionrequest.ID(awID(3000+w.nextReq)), awTenant, requester.ID(), permission.FromConstant(perm), days, "needed for the quarterly close", testNow)
	if err != nil {
		t.Fatalf("permissionrequest.New: %v", err)
	}
	if err := w.reqs.Add(t.Context(), r); err != nil {
		t.Fatalf("add request: %v", err)
	}
	return r
}

func (w *prWorld) approveAs(a authority.Actor, r *permissionrequest.Request) error {
	return w.approve.Handle(w.t.Context(), command.ApprovePermissionRequestCommand{TenantID: awTenant, RequestID: r.ID(), DecisionReason: "ok", Actor: a})
}

func (w *prWorld) denyAs(a authority.Actor, r *permissionrequest.Request) error {
	return w.deny.Handle(w.t.Context(), command.DenyPermissionRequestCommand{TenantID: awTenant, RequestID: r.ID(), DecisionReason: "not now", Actor: a})
}

func grantOf(m *membership.Membership, name string) (membership.GrantedOverride, bool) {
	for _, g := range m.GrantedPermissions() {
		if g.Permission.Name() == name {
			return g, true
		}
	}
	return membership.GrantedOverride{}, false
}

// prCast is a Team Lead T with one report E (the chain's cast), a Sales Manager
// above both, an Administrator and an unrelated Sales Executive.
type prCast struct {
	tl, exec, mgr, admin, other *membership.Membership
}

func (w *prWorld) cast(t *testing.T) prCast {
	t.Helper()
	tl := w.member(t, w.teamLead)
	return prCast{
		tl:    tl,
		exec:  w.memberReporting(t, tl.ID(), w.exec),
		mgr:   w.member(t, w.manager),
		admin: w.member(t, w.admin),
		other: w.member(t, w.exec),
	}
}

func TestPermissionRequest_ZeroActorDeniedBeforeLock(t *testing.T) {
	t.Parallel()
	w := newPRWorld(t)
	c := w.cast(t)
	r := w.pending(t, c.exec, permission.IdentityPermissions.Crm.Leads.Read, 0)
	if err := w.approveAs(authority.Actor{}, r); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("approve: %v, want ErrNoAuthority", err)
	}
	if err := w.denyAs(authority.Actor{}, r); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("deny: %v, want ErrNoAuthority", err)
	}
	if _, err := w.queue.Handle(t.Context(), command.ListDecidablePermissionRequestsQuery{TenantID: awTenant}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("queue: %v, want ErrNoAuthority", err)
	}
	if err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: r.ID()}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("view: %v, want ErrPermissionRequestNotFound", err)
	}
	if w.lock.calls != 0 {
		t.Fatalf("lock taken %d times for a zero actor", w.lock.calls)
	}
	h := command.NewRequestPermissionElevationHandler(w.reqs, w.members, awClock, func() permissionrequest.ID { return permissionrequest.ID(awID(3999)) })
	if _, err := h.Handle(t.Context(), command.RequestPermissionElevationCommand{TenantID: awTenant, RequesterMembershipID: c.exec.ID(), Permission: permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), Reason: "needed for the quarterly close"}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("submit with a zero actor: %v, want ErrNoAuthority", err)
	}
}

func TestSubmit_ImpersonationSessionCannotSubmit(t *testing.T) {
	t.Parallel()
	w := newPRWorld(t)
	c := w.cast(t)
	rank := authority.RankOwner.Int()
	imp, err := authority.NewActor(authority.ActorInput{MembershipID: c.exec.ID(), TenantID: awTenant, Rank: &rank, IsImpersonation: true,
		EffectivePermissions: []string{permission.IdentityPermissions.Meta.TenantAdmin}})
	if err != nil {
		t.Fatal(err)
	}
	h := command.NewRequestPermissionElevationHandler(w.reqs, w.members, awClock, func() permissionrequest.ID { return permissionrequest.ID(awID(3998)) })
	_, err = h.Handle(t.Context(), command.RequestPermissionElevationCommand{TenantID: awTenant, RequesterMembershipID: c.exec.ID(), Permission: permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read), Reason: "needed for the quarterly close", Actor: imp})
	if !errors.Is(err, authority.ErrImpersonationNotAllowed) {
		t.Fatalf("submit during impersonation: %v, want ErrImpersonationNotAllowed", err)
	}
}

func TestApprove_ManagerNeedsApproveAndTheHeldPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)

	// the chain: the Team Lead does not hold identity.users.update_permissions
	chain := w.pending(t, c.exec, p.Users.UpdatePermissions, 0)
	if err := w.approveAs(tl, chain); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Fatalf("approve an unheld permission: %v, want ErrGrantExceedsAuthority", err)
	}
	if got, _ := w.reqs.GetByID(t.Context(), awTenant, chain.ID()); got.State() != permissionrequest.StatePending {
		t.Errorf("a refused approval changed the request to %s", got.State())
	}
	if _, ok := grantOf(c.exec, p.Users.UpdatePermissions); ok {
		t.Fatal("the requester holds identity.users.update_permissions after a refused approval")
	}

	// a held permission, for a report: approved, exactly that permission, the stored duration
	ok := w.pending(t, c.exec, p.Crm.Leads.Read, 14)
	if err := w.approveAs(tl, ok); err != nil {
		t.Fatalf("approve a held permission for a report: %v", err)
	}
	g, found := grantOf(c.exec, p.Crm.Leads.Read)
	if !found || !g.ExpiresAt.Equal(testNow.Add(14*24*time.Hour)) {
		t.Fatalf("grant = %+v (found %v), want leads.read expiring at now+14d", g, found)
	}
	if got, _ := w.reqs.GetByID(t.Context(), awTenant, ok.ID()); got.State() != permissionrequest.StateApproved || got.ApproverMembershipID() != c.tl.ID() {
		t.Errorf("request after approval = %s by %s", got.State(), got.ApproverMembershipID())
	}
	if len(c.exec.GrantedPermissions()) != 1 {
		t.Errorf("approval conferred %d grants, want exactly 1", len(c.exec.GrantedPermissions()))
	}

	// without identity.roles.approve the Team Lead is not an approver at all
	noApprove := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Crm.Leads.Read)
	again := w.pending(t, c.exec, p.Crm.Leads.ReadAll, 0)
	if err := w.approveAs(noApprove, again); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("manager without roles.approve: %v, want ErrPermissionRequestNotFound (a caller who may not even deny it sees no request)", err)
	}
}

func TestApprove_WhoMay(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	r := w.pending(t, c.exec, p.Crm.Leads.Read, 0)

	mgrActor := actorAs(t, c.mgr.ID(), authority.RankManager, p.Roles.Approve, p.Crm.Leads.Read)
	if err := w.approveAs(mgrActor, r); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("a manager who is not the requester's manager: %v, want ErrPermissionRequestNotFound", err)
	}
	peerTL := actorAs(t, w.member(t, w.teamLead).ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	if err := w.approveAs(peerTL, w.pending(t, c.tl, p.Crm.Leads.Read, 0)); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("approve a peer's request: %v, want ErrPermissionRequestNotFound", err)
	}
	self := actorAs(t, c.exec.ID(), authority.RankUser, p.Roles.Approve, p.Crm.Leads.Read)
	if err := w.approveAs(self, r); !errors.Is(err, authority.ErrSelfTarget) {
		t.Errorf("self approval: %v, want ErrSelfTarget", err)
	}
	rank := authority.RankOwner.Int()
	imp, _ := authority.NewActor(authority.ActorInput{MembershipID: c.mgr.ID(), TenantID: awTenant, Rank: &rank, IsImpersonation: true, EffectivePermissions: tenantAdminEffective()})
	if err := w.approveAs(imp, r); !errors.Is(err, authority.ErrImpersonationNotAllowed) {
		t.Errorf("approve during impersonation: %v, want ErrImpersonationNotAllowed (about the session, answered before any read)", err)
	}
	// an Administrator without tenant.admin approves day-to-day work, never the authority-and-money set
	admin := actorAs(t, c.admin.ID(), authority.RankAdmin, p.Crm.Leads.Read)
	if err := w.approveAs(admin, r); err != nil {
		t.Errorf("admin approves a day-to-day permission for a user: %v", err)
	}
	if err := w.approveAs(admin, w.pending(t, c.exec, p.Users.UpdatePermissions, 0)); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("admin approves a must-hold permission they lack: %v, want ErrGrantExceedsAuthority", err)
	}
	// the owner approves anything requestable
	owner := actorAs(t, w.member(t, w.owner).ID(), authority.RankOwner, tenantAdminEffective()...)
	if err := w.approveAs(owner, w.pending(t, c.other, p.Users.UpdatePermissions, 0)); err != nil {
		t.Errorf("owner approves a must-hold permission: %v", err)
	}
	// a read-only platform operator in the platform tenant follows rank like anyone else
	platRank := authority.RankNone.Int()
	plat, _ := authority.NewActor(authority.ActorInput{MembershipID: w.member(t).ID(), TenantID: awTenant, Rank: &platRank,
		IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.TenantsView}})
	if err := w.approveAs(plat, w.pending(t, c.other, p.Crm.Leads.Read, 0)); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("read-only operator in its own tenant: %v, want ErrPermissionRequestNotFound", err)
	}
}

func TestApprove_CheckOrderAuthorityBeforeState(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	stranger := actorAs(t, c.other.ID(), authority.RankUser, p.Roles.Approve)

	r := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	if err := w.denyAs(tl, r); err != nil {
		t.Fatalf("deny: %v", err)
	}
	// non-pending: the eligible approver learns 409; a stranger learns only 403 (no state oracle)
	if err := w.approveAs(tl, r); !errors.Is(err, command.ErrPermissionRequestNotPending) {
		t.Errorf("eligible approver, decided request: %v, want ErrPermissionRequestNotPending", err)
	}
	if err := w.approveAs(stranger, r); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("stranger, decided request: %v, want ErrPermissionRequestNotFound", err)
	}
	if err := w.denyAs(stranger, r); errors.Is(err, command.ErrPermissionRequestNotPending) {
		t.Errorf("stranger denies a decided request and learns its state: %v", err)
	}
	// a stored non-requestable row: the eligible approver gets 422 and the row stays pending; a stranger 403
	old := w.pendingForged(t, c.exec.ID(), p.Meta.TenantAdmin)
	if err := w.approveAs(tl, old); !errors.Is(err, permissionrequest.ErrPermissionNotRequestable) {
		t.Errorf("stored tenant.admin request, eligible approver: %v, want ErrPermissionNotRequestable", err)
	}
	if err := w.approveAs(stranger, old); errors.Is(err, permissionrequest.ErrPermissionNotRequestable) {
		t.Errorf("stranger learns the stored permission name: %v", err)
	}
	if got, _ := w.reqs.GetByID(t.Context(), awTenant, old.ID()); got.State() != permissionrequest.StatePending {
		t.Errorf("stored non-requestable request is %s, want pending", got.State())
	}
	if err := w.denyAs(tl, old); err != nil {
		t.Errorf("the approver can still deny it: %v", err)
	}
	// not found
	if err := w.approve.Handle(t.Context(), command.ApprovePermissionRequestCommand{TenantID: awTenant, RequestID: permissionrequest.ID(awID(3500)), Actor: tl}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("unknown request: %v, want ErrPermissionRequestNotFound", err)
	}
}

// pendingForged files a pending request that names a permission the aggregate
// would refuse today (an old row from before requestability was enforced).
func (w *prWorld) pendingForged(t *testing.T, requester memberid.ID, name string) *permissionrequest.Request {
	t.Helper()
	w.nextReq++
	r := permissionrequest.UnmarshalFromDB(permissionrequest.Snapshot{
		ID: permissionrequest.ID(awID(3000 + w.nextReq)), TenantID: awTenant, RequesterMembershipID: requester,
		Permission: permission.FromConstant(name), DurationDays: 7, Reason: "needed for the quarterly close",
		State: permissionrequest.StatePending, CreatedAt: testNow, UpdatedAt: testNow,
	})
	if err := w.reqs.Add(t.Context(), r); err != nil {
		t.Fatalf("add request: %v", err)
	}
	return r
}

func TestApprove_RequesterNoLongerActiveIsAConflict(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	r := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	if err := w.members.UpdateByID(t.Context(), awTenant, c.exec.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.MarkLeft("left the company", membership.HandoverPlan{}, testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.approveAs(tl, r); !errors.Is(err, command.ErrPermissionRequestRequesterInactive) {
		t.Fatalf("approve for a deactivated requester: %v, want ErrPermissionRequestRequesterInactive", err)
	}
	if got, _ := w.reqs.GetByID(t.Context(), awTenant, r.ID()); got.State() != permissionrequest.StatePending {
		t.Errorf("request is %s, want pending", got.State())
	}
	if len(c.exec.GrantedPermissions()) != 0 {
		t.Error("a grant was written for a deactivated requester")
	}
	if err := w.denyAs(tl, r); err != nil {
		t.Errorf("deny for a deactivated requester: %v", err)
	}
	// the requester's membership gone entirely: not found
	gone := w.pendingForged(t, memberid.ID(awID(4444)), p.Crm.Leads.Read)
	if err := w.approveAs(tl, gone); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("requester membership missing: %v, want ErrPermissionRequestNotFound", err)
	}
}

func TestApprove_KeepsExistingOverridesAndNeverShortensAGrant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	// The approver holds, by override, what they approve: the policy decides on the
	// permissions resolved from the stored facts, not on the token's claim alone.
	tl := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.teamLead.ID()}, GrantedPermissions: []membership.GrantedOverride{
		{Permission: permission.FromConstant(p.Crm.Leads.ReadAll)}, {Permission: permission.FromConstant(p.Crm.Leads.Assign)}}})
	permanent := permission.FromConstant(p.Crm.Leads.ReadAll)
	timed := permission.FromConstant(p.Crm.Leads.Assign)
	revoked := permission.FromConstant(p.Crm.Leads.Read)
	exec := w.memberSnap(t, membership.Snapshot{
		RoleAssignments: []role.ID{w.exec.ID()}, ReportsTo: tl.ID(),
		GrantedPermissions: []membership.GrantedOverride{
			{Permission: permanent},
			{Permission: timed, ExpiresAt: testNow.Add(2 * 24 * time.Hour)},
			{Permission: permission.FromConstant(p.Inventory.Stock.Read), ExpiresAt: testNow.Add(-time.Hour)}, // expired: dropped
		},
		RevokedPermissions: []*permission.Permission{revoked, permission.FromConstant(p.Orders.Orders.Read)},
	})
	actor := actorAs(t, tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign, p.Crm.Leads.Read)
	for _, perm := range []string{p.Crm.Leads.ReadAll, p.Crm.Leads.Assign} {
		if err := w.approveAs(actor, w.pending(t, exec, perm, 7)); err != nil {
			t.Fatalf("approve %s: %v", perm, err)
		}
	}
	// A name on the revoked list is an un-revoke: a Team Lead may not lift it
	// even while holding the name (hierarchy round 5); an Administrator may.
	rq := w.pending(t, exec, revoked.Name(), 7)
	if err := w.approveAs(actor, rq); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Fatalf("Team Lead approves a revoked name: %v, want ErrGrantExceedsAuthority", err)
	}
	adm := w.member(t, w.admin)
	if err := w.approveAs(actorAs(t, adm.ID(), authority.RankAdmin, tenantAdminEffective()...), rq); err != nil {
		t.Fatalf("Administrator approves the revoked name: %v", err)
	}
	if g, _ := grantOf(exec, permanent.Name()); !g.ExpiresAt.IsZero() {
		t.Errorf("a permanent grant became time-bound: %v", g.ExpiresAt)
	}
	if g, _ := grantOf(exec, timed.Name()); !g.ExpiresAt.Equal(testNow.Add(7 * 24 * time.Hour)) {
		t.Errorf("a 2-day grant approved for 7 days expires at %v, want now+7d", g.ExpiresAt)
	}
	// Someone else's approval leaves the expired row exactly as it was (history is not lost).
	if g, ok := grantOf(exec, p.Inventory.Stock.Read); !ok || !g.ExpiresAt.Equal(testNow.Add(-time.Hour)) {
		t.Errorf("the expired grant after an approval = %+v (found %v), want it untouched", g, ok)
	}
	if g, ok := grantOf(exec, revoked.Name()); !ok || g.ExpiresAt.IsZero() {
		t.Errorf("approved leads.read = %+v (%v), want a timed grant", g, ok)
	}
	if got := exec.RevokedPermissions(); len(got) != 1 || got[0].Name() != p.Orders.Orders.Read {
		t.Errorf("revoked after approval = %v, want only orders.orders.read (the approved name leaves the list)", got)
	}
}

func TestDeny_Authority(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	r := w.pending(t, c.exec, p.Users.UpdatePermissions, 0)
	// denying needs eligibility only, not the permission
	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve)
	mgr := actorAs(t, c.mgr.ID(), authority.RankManager, p.Roles.Approve)
	if err := w.denyAs(mgr, r); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("deny by a non-manager manager: %v, want ErrPermissionRequestNotFound", err)
	}
	if err := w.denyAs(tl, r); err != nil {
		t.Fatalf("deny by the manager: %v", err)
	}
	if err := w.denyAs(tl, r); !errors.Is(err, command.ErrPermissionRequestNotPending) {
		t.Errorf("deny twice: %v, want ErrPermissionRequestNotPending", err)
	}
	self := actorAs(t, c.exec.ID(), authority.RankUser, p.Roles.Approve)
	if err := w.denyAs(self, w.pending(t, c.exec, p.Crm.Leads.Read, 0)); !errors.Is(err, authority.ErrSelfTarget) {
		t.Errorf("self deny: %v, want ErrSelfTarget", err)
	}
}

func TestPermissionRequestVisibilityAndQueue(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	tlOther := w.member(t, w.teamLead)
	execOfOther := w.memberReporting(t, tlOther.ID(), w.exec)
	mine := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	theirs := w.pending(t, execOfOther, p.Crm.Leads.Read, 0)
	ownTL := w.pending(t, c.tl, p.Crm.Leads.Read, 0)

	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve)
	exec := actorAs(t, c.exec.ID(), authority.RankUser)
	admin := actorAs(t, c.admin.ID(), authority.RankAdmin)
	other := actorAs(t, c.other.ID(), authority.RankUser, p.Roles.Approve)
	canSee := func(a authority.Actor, r *permissionrequest.Request) bool {
		err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: r.ID(), Actor: a})
		if err != nil && !errors.Is(err, command.ErrPermissionRequestNotFound) {
			t.Fatalf("view: %v", err)
		}
		return err == nil
	}
	for name, want := range map[string]struct {
		a   authority.Actor
		r   *permissionrequest.Request
		see bool
	}{
		"requester sees their own":           {exec, mine, true},
		"the manager sees a report's":        {tl, mine, true},
		"an Administrator sees it":           {admin, mine, true},
		"a peer manager does not":            {actorAs(t, tlOther.ID(), authority.RankTeamLead, p.Roles.Approve), mine, false},
		"an unrelated executive does not":    {other, mine, false},
		"the manager does not see theirs":    {tl, theirs, false},
		"a manager does not see their own's": {tl, ownTL, true}, // own request: the requester
	} {
		if got := canSee(want.a, want.r); got != want.see {
			t.Errorf("%s: visible=%v, want %v", name, got, want.see)
		}
	}
	if err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: permissionrequest.ID(awID(3777)), Actor: admin}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("missing id: %v, want not found (same answer as a hidden request)", err)
	}

	queueOf := func(a authority.Actor) map[permissionrequest.ID]bool {
		res, err := w.queue.Handle(t.Context(), command.ListDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: a})
		if err != nil {
			t.Fatalf("queue: %v", err)
		}
		out := map[permissionrequest.ID]bool{}
		for _, it := range res.Page.Items {
			out[it.Request.ID()] = true
		}
		return out
	}
	if q := queueOf(tl); len(q) != 1 || !q[mine.ID()] {
		t.Errorf("Team Lead's queue = %v, want only their report's request", q)
	}
	if q := queueOf(admin); len(q) != 3 {
		t.Errorf("Administrator's queue holds %d requests, want all 3 (outranks every requester)", len(q))
	}
	if q := queueOf(exec); len(q) != 0 {
		t.Errorf("an executive's queue = %v, want empty", q)
	}
}

// countingMembers counts membership loads, to prove the queue loads each
// distinct requester once however many requests that requester filed.
type countingMembers struct {
	*membershiptest.FakeRepository
	gets    int
	batches int
	batched int
}

func (c *countingMembers) GetByIDs(ctx context.Context, tid tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error) {
	c.batches++
	c.batched += len(ids)
	return c.FakeRepository.GetByIDs(ctx, tid, ids)
}

func (c *countingMembers) GetByID(ctx context.Context, tid tenancy.ID, id memberid.ID) (*membership.Membership, error) {
	c.gets++
	return c.FakeRepository.GetByID(ctx, tid, id)
}

func TestApproverQueue_LoadsEachRequesterOnce(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	cm := &countingMembers{FakeRepository: w.members}
	queue := command.NewListDecidablePermissionRequestsHandler(fakeUoW{}, w.reqs, cm, w.roles, anyPersons{}, awClock)
	// one requester, many requests; a second requester with one
	for _, perm := range []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign, p.Inventory.Stock.Read, p.Orders.Orders.Read} {
		w.pending(t, c.exec, perm, 0)
	}
	w.pending(t, c.other, p.Crm.Leads.Read, 0)
	admin := actorAs(t, c.admin.ID(), authority.RankAdmin)
	res, err := queue.Handle(t.Context(), command.ListDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: admin})
	if err != nil || len(res.Page.Items) != 6 {
		t.Fatalf("queue = %d items, %v; want 6", len(res.Page.Items), err)
	}
	if cm.gets != 1 || cm.batches != 1 || cm.batched != 2 {
		t.Errorf("membership reads = %d single + %d batch of %d ids, want the caller once and ONE batch of the 2 distinct requesters", cm.gets, cm.batches, cm.batched)
	}
	if res.Page.HasMore {
		t.Error("HasMore with a window larger than the queue")
	}
}

// ----- approving a name that is on the requester's revoked list ---------------

// A revoked override is a deliberate "this member must not have X". Approving X
// for them is an un-revoke, so it needs the same authority as changing their
// overrides (authority.MayChangeOverrides: act on the member and hold X under
// the ceiling rules) on top of MayApprove.
func TestApprove_UnrevokeNeedsTheAuthorityToChangeOverrides(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	tl := w.member(t, w.teamLead)
	revokedExec := func() *membership.Membership {
		return w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()}, ReportsTo: tl.ID(),
			RevokedPermissions: []*permission.Permission{permission.FromConstant(p.Crm.Leads.Assign)}})
	}
	// An Administrator without tenant.admin approves day-to-day permissions without holding them...
	adminM := w.member(t, w.admin)
	admin := actorAs(t, adminM.ID(), authority.RankAdmin, p.Crm.Leads.Read)
	plain := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()}, ReportsTo: tl.ID()})
	if err := w.approveAs(admin, w.pending(t, plain, p.Crm.Leads.Assign, 0)); err != nil {
		t.Fatalf("control: the Administrator approves a day-to-day permission that is not revoked: %v", err)
	}
	// ...but cannot un-revoke one, because changing overrides needs the permission itself.
	exec := revokedExec()
	r := w.pending(t, exec, p.Crm.Leads.Assign, 0)
	w.rotations = nil
	if err := w.approveAs(admin, r); !isErr(err, authority.ErrGrantExceedsAuthority) {
		t.Fatalf("an approver who does not hold the name un-revokes it: %v, want ErrGrantExceedsAuthority", err)
	}
	if got, _ := w.reqs.GetByID(t.Context(), awTenant, r.ID()); got.State() != permissionrequest.StatePending {
		t.Errorf("the refused approval left the request %s, want pending", got.State())
	}
	if len(exec.RevokedPermissions()) != 1 || len(exec.GrantedPermissions()) != 0 || len(w.rotations) != 0 {
		t.Errorf("the refused approval changed state: revoked %v, granted %v, rotations %v", exec.RevokedPermissions(), exec.GrantedPermissions(), w.rotations)
	}
	// The owner holds everything: the approval un-revokes.
	owner := actorAs(t, w.member(t, w.owner).ID(), authority.RankOwner, tenantAdminEffective()...)
	if err := w.approveAs(owner, r); err != nil {
		t.Fatalf("owner approves the un-revoke: %v", err)
	}
	if len(exec.RevokedPermissions()) != 0 {
		t.Errorf("the revoke is still there after the owner's approval: %v", exec.RevokedPermissions())
	}
	if _, ok := grantOf(exec, p.Crm.Leads.Assign); !ok {
		t.Error("the approved permission was not granted")
	}
}

// Lane OW: the profile write carries the member's mobile. Absent leaves it as it is; the member sets
// their own; another member's is set only at the Administrator tier, so a manager may still edit a
// report's designation (and resend the mobile it already holds) but not change the number.
//
// Round 1 (review I-2): who set the number is stored with it, from the actor's tier. An admin's number
// (their own included) is admin-set and the update says so; a member's own is kept but not admin-set; an
// admin re-saving a member's own number endorses it; a resend below the tier changes nothing.
func TestUpdateUserProfile_Mobile(t *testing.T) {
	t.Parallel()
	const mobile, other = "+919829012345", "+919829054321"
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name         string
		by           string // self, adminself, admin or manager
		start        string
		startByAdmin bool
		mobile       *string
		want         string
		wantErr      error
		// byAdmin: the stored number is admin-set; event: the profile update says the mobile changed, and
		// eventByAdmin that an admin set it (only then may it move customers).
		byAdmin, event, eventByAdmin bool
	}{
		{name: "the member sets their own", by: "self", mobile: ptr("98290 12345"), want: mobile, event: true},
		{name: "an admin sets a report's", by: "admin", mobile: ptr(mobile), want: mobile, byAdmin: true, event: true, eventByAdmin: true},
		{name: "an admin sets their own", by: "adminself", mobile: ptr(mobile), want: mobile, byAdmin: true, event: true, eventByAdmin: true},
		{name: "an admin re-saving the member's own number endorses it", by: "admin", start: mobile, mobile: ptr(mobile), want: mobile, byAdmin: true, event: true, eventByAdmin: true},
		{name: "the member re-saving an admin's number keeps it admin-set", by: "self", start: mobile, startByAdmin: true, mobile: ptr(mobile), want: mobile, byAdmin: true},
		{name: "the member's own new number is not admin-set", by: "self", start: mobile, startByAdmin: true, mobile: ptr(other[:len(other)-1] + "9"), want: other[:len(other)-1] + "9", event: true},
		{name: "an admin clears it", by: "admin", start: mobile, startByAdmin: true, mobile: ptr(""), want: "", event: true},
		{name: "a manager may not set a report's", by: "manager", mobile: ptr(mobile), wantErr: authority.ErrAdminTierOnly},
		{name: "a manager may resend the one it holds", by: "manager", start: mobile, mobile: ptr(mobile), want: mobile},
		{name: "absent leaves it as it is", by: "manager", start: mobile, want: mobile},
		{name: "an invalid number is refused", by: "admin", mobile: ptr("12345"), wantErr: membership.ErrMobileInvalid},
		{name: "another current member's number is refused", by: "admin", mobile: ptr(other), wantErr: membership.ErrMobileTaken},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			adminM, mgr := w.member(t, w.admin), w.member(t, w.manager)
			w.memberSnap(t, membership.Snapshot{Mobile: other, MobileSetByAdmin: true})
			targetRole := w.exec
			if c.by == "adminself" {
				targetRole = w.admin // the command re-reads the actor's rank from their roles
			}
			target := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{targetRole}), ReportsTo: mgr.ID(), Mobile: c.start, MobileSetByAdmin: c.startByAdmin})
			actor := map[string]authority.Actor{
				"self":      actorAs(t, target.ID(), authority.RankUser),
				"adminself": actorAs(t, target.ID(), authority.RankAdmin, tenantAdminEffective()...),
				"admin":     actorAs(t, adminM.ID(), authority.RankAdmin, tenantAdminEffective()...),
				"manager":   actorAs(t, mgr.ID(), authority.RankManager, permission.IdentityPermissions.Users.Update),
			}[c.by]
			h := command.NewUpdateUserProfileHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, awClock)
			err := h.Handle(t.Context(), command.UpdateUserProfileCommand{TenantID: awTenant, MembershipID: target.ID(), Designation: "Rep", Mobile: c.mobile, Actor: actor})
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("err = %v, want %v", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			got, err := w.members.GetByID(t.Context(), awTenant, target.ID())
			if err != nil || got.Mobile() != c.want || got.Designation() != "Rep" || got.MobileSetByAdmin() != c.byAdmin {
				t.Fatalf("member = %q %q admin-set %v, %v; want mobile %q admin-set %v", got.Mobile(), got.Designation(), got.MobileSetByAdmin(), err, c.want, c.byAdmin)
			}
			changed, byAdmin := false, false
			for _, e := range got.PullEvents() {
				if ev, ok := e.(membership.ProfileUpdatedEvent); ok {
					changed, byAdmin = ev.MobileChanged, ev.MobileSetByAdmin
				}
			}
			if changed != c.event || byAdmin != c.eventByAdmin {
				t.Fatalf("the update says changed %v, admin-set %v; want %v, %v", changed, byAdmin, c.event, c.eventByAdmin)
			}
		})
	}
}

// Lane OW: adding a member may give their mobile; it is stored in E.164 and a bad one adds nobody.
func TestCreateUser_Mobile(t *testing.T) {
	t.Parallel()
	addr, err := email.New("recruit@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	cmd := func(mobile string) command.CreateUserCommand {
		return command.CreateUserCommand{Actor: superActor(t), TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Email: addr,
			Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "Recruit", LastName: "Test", Mobile: mobile}
	}
	members := newFakeMembershipRepo()
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), members, defaultTenantRepo(t), func() time.Time { return testNow }, testNewPersonID, testNewMembershipID)
	if _, err := h.Handle(t.Context(), cmd("12345")); !errors.Is(err, membership.ErrMobileInvalid) {
		t.Fatalf("a bad mobile: %v, want ErrMobileInvalid", err)
	}
	res, err := h.Handle(t.Context(), cmd("0 98290-12345"))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	m, err := members.GetByID(t.Context(), tenancy.ID("11111111-1111-1111-1111-111111111111"), res.MembershipID)
	if err != nil || m.Mobile() != "+919829012345" || !m.MobileSetByAdmin() {
		t.Fatalf("member mobile = %q admin-set %v, %v; want admin-set (the creator set it)", m.Mobile(), m.MobileSetByAdmin(), err)
	}
}

// Lane OW: a team import row may carry the member's mobile. One given twice in the chunk or one a current
// member holds (whoever set it: the clash counts every holder) fails the row under `mobile`; a leaver's
// number is free again; a committed row stores it in E.164, admin-set (the import is an admin's).
// Round 1 (review M-5, controller call): a number that is no Indian mobile is optional data lost, not a
// failed row: the member lands without it and the row warns `mobile_invalid`.
func TestImportMembers_Mobile(t *testing.T) {
	t.Parallel()
	const held, leaver = "+919829012345", "+919829054321"
	withMobile := func(r command.ImportMemberRow, m string) command.ImportMemberRow { r.Mobile = m; return r }
	w := newImportWorld(t)
	w.memberSnap(t, membership.Snapshot{Mobile: held}) // the member's own number: still held
	w.memberSnap(t, membership.Snapshot{Mobile: leaver, Status: membership.StatusLeft, LeftAt: testNow})
	rows := []command.ImportMemberRow{
		withMobile(importRow("bad@import.test", w.exec), "12345"),
		withMobile(importRow(faketest.New(t).Email("held"), w.exec), "98290 12345"),
		withMobile(importRow(faketest.New(t).Email("one"), w.exec), "+91 98290 11111"),
		withMobile(importRow(faketest.New(t).Email("twice"), w.exec), "9829011111"),
		withMobile(importRow(faketest.New(t).Email("leaver"), w.exec), "09829054321"),
		importRow(faketest.New(t).Email("none"), w.exec),
	}
	results, err := w.run(t, w.adminActor(t), true, rows...)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	want := map[int]map[string][]string{1: {"mobile": {"mobile_taken"}}, 3: {"mobile": {"duplicate_in_import"}}}
	if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
	if w := results[0].Warnings; fmt.Sprint(w) != "[mobile_invalid]" {
		t.Fatalf("the bad mobile's row warns %v, want [mobile_invalid]", w)
	}
	results, err = w.run(t, w.adminActor(t), false, rows[0], rows[2], rows[4], rows[5])
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 4)
	got := map[string]string{}
	for _, r := range results {
		m, err := w.members.GetByID(t.Context(), awTenant, memberid.ID(r.ID))
		if err != nil {
			t.Fatalf("member %s: %v", r.ID, err)
		}
		if m.MobileSetByAdmin() != (m.Mobile() != "") {
			t.Fatalf("member %s: mobile %q admin-set %v, want admin-set with a number", r.ID, m.Mobile(), m.MobileSetByAdmin())
		}
		got[r.ID] = m.Mobile()
		w.registeredOf(t, r.ID) // the member is registered (the number rides no event)
	}
	if got[results[0].ID] != "" || got[results[1].ID] != "+919829011111" || got[results[2].ID] != leaver || got[results[3].ID] != "" {
		t.Fatalf("mobiles = %v", got)
	}
}

// A number taken between the judgement and the write (the index refuses it) is the company changing
// under the commit, as for an address.
func TestImportMembers_MobileTakenMeanwhileIsConflict(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	w.memberships = mobileTakenMembers{w.members}
	_, err := w.run(t, w.adminActor(t), false, importRow(faketest.New(t).Email("one"), w.exec))
	if !errors.Is(err, bulkimport.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

type mobileTakenMembers struct{ membership.Repository }

func (mobileTakenMembers) AddMany(context.Context, tenancy.ID, []*membership.Membership) error {
	return membership.ErrMobileTaken
}
