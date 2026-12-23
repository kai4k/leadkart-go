package command_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy/rolehierarchytest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newFakeEdgeRepo aliases the co-located rolehierarchytest fake.
func newFakeEdgeRepo() *rolehierarchytest.FakeRepository {
	return rolehierarchytest.NewFakeRepository()
}

// fakeUoW is a no-op UnitOfWork that calls fn directly. The fakes don't use
// TxFromContext; real-tx atomicity is covered by adapter integration tests.
type fakeUoW struct{}

func (fakeUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

func newRoleID() role.ID { return role.ID(ids.NewV7().String()) }
func newEdgeID() rolehierarchy.ID {
	return rolehierarchy.ID(ids.NewV7().String())
}

// roleHandlers are the seven role commands over one authzWorld.
type roleHandlers struct {
	create  command.CreateRoleHandler
	update  command.UpdateRoleHandler
	replace command.ReplaceRolePermissionsHandler
	grant   command.GrantRolePermissionHandler
	revoke  command.RevokeRolePermissionHandler
	del     command.DeactivateRoleHandler
	react   command.ReactivateRoleHandler
	parent  command.SetRoleParentHandler
	edges   *rolehierarchytest.FakeRepository
}

func (w *authzWorld) roleHandlersWith(edges rolehierarchy.Repository, uow pg.UnitOfWork) roleHandlers {
	l := command.AuthorityLocker(w.lock)
	p, lg := anyPersons{}, w.recordingLogins()
	fe, _ := edges.(*rolehierarchytest.FakeRepository)
	return roleHandlers{
		create:  command.NewCreateRoleHandler(uow, l, w.members, w.roles, p, edges, awClock, newRoleID, newEdgeID),
		update:  command.NewUpdateRoleHandler(uow, l, w.members, w.roles, p, lg, testNewStamp, awClock),
		replace: command.NewReplaceRolePermissionsHandler(uow, l, w.members, w.roles, p, lg, testNewStamp, awClock),
		grant:   command.NewGrantRolePermissionHandler(uow, l, w.members, w.roles, p, lg, testNewStamp, awClock),
		revoke:  command.NewRevokeRolePermissionHandler(uow, l, w.members, w.roles, p, lg, testNewStamp, awClock),
		del:     command.NewDeactivateRoleHandler(uow, l, w.members, w.roles, p, lg, testNewStamp, awClock),
		react:   command.NewReactivateRoleHandler(uow, l, w.members, w.roles, p, lg, testNewStamp, awClock),
		parent:  command.NewSetRoleParentHandler(uow, l, w.members, w.roles, p, edges, awClock, newEdgeID),
		edges:   fe,
	}
}

func (w *authzWorld) roleHandlers() roleHandlers {
	return w.roleHandlersWith(newFakeEdgeRepo(), fakeUoW{})
}

// customRole adds a live custom role at level to the world's repository.
func (w *authzWorld) customRole(t *testing.T, name string, level int, perms ...string) *role.Role {
	t.Helper()
	w.next++
	return w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(w.next)), TenantID: awTenant, Name: name, HierarchyLevel: level, CreatedAt: testNow, IsActive: true}, perms...)
}

func (w *authzWorld) adminActor(t *testing.T) authority.Actor {
	t.Helper()
	return actorAs(t, w.member(t, w.admin).ID(), authority.RankAdmin, tenantAdminEffective()...)
}

func TestRoleCommands_ZeroActorDeniedBeforeLock(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	r := w.customRole(t, "Custom", 60)
	h := w.roleHandlers()
	ctx := t.Context()
	_, createErr := h.create.Handle(ctx, command.CreateRoleCommand{TenantID: awTenant, Name: "X Role", HierarchyLevel: 40})
	cases := map[string]error{
		"create":     createErr,
		"update":     h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), Name: "Y Role", HierarchyLevel: -1}),
		"replace":    h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: r.ID(), PermissionNames: []string{}}),
		"grant":      h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: permission.IdentityPermissions.Crm.Leads.Read}),
		"revoke":     h.revoke.Handle(ctx, command.RevokeRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: permission.IdentityPermissions.Crm.Leads.Read}),
		"deactivate": h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: r.ID()}),
		"parent":     h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: r.ID()}),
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

func TestRoleCommands_RunUnderTheTenantLock(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	r := w.customRole(t, "Custom", 60, permission.IdentityPermissions.Crm.Leads.Read)
	h := w.roleHandlers()
	admin := w.adminActor(t)
	ctx := t.Context()
	steps := []func() error{
		func() error {
			_, err := h.create.Handle(ctx, command.CreateRoleCommand{TenantID: awTenant, Name: "Lead", HierarchyLevel: 40, Actor: admin})
			return err
		},
		func() error {
			return h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), Name: "Renamed", HierarchyLevel: -1, Actor: admin})
		},
		func() error {
			return h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: r.ID(), PermissionNames: []string{permission.IdentityPermissions.Crm.Leads.Read}, Actor: admin})
		},
		func() error {
			return h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: permission.IdentityPermissions.Crm.Leads.ReadAll, Actor: admin})
		},
		func() error {
			return h.revoke.Handle(ctx, command.RevokeRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: permission.IdentityPermissions.Crm.Leads.ReadAll, Actor: admin})
		},
		func() error {
			return h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: r.ID(), NewParentID: w.manager.ID(), Actor: admin})
		},
		func() error {
			return h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: r.ID(), Actor: admin})
		},
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if w.lock.calls != i+1 {
			t.Fatalf("after step %d lock calls = %d, want %d", i, w.lock.calls, i+1)
		}
	}
	if r.IsActive() {
		t.Error("custom role not deactivated by the Administrator")
	}
}

func TestCreateRole_PolicyDecides(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	mgrM := w.member(t, w.manager)
	mgr := actorAs(t, mgrM.ID(), authority.RankManager, permission.IdentityPermissions.Crm.Leads.Read)
	create := func(a authority.Actor, level int, parent role.ID) error {
		_, err := h.create.Handle(t.Context(), command.CreateRoleCommand{TenantID: awTenant, Name: "Brand New", HierarchyLevel: level, ParentRoleID: parent, Actor: a})
		return err
	}
	if err := create(mgr, role.HierarchyLevelManager, ""); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("manager creates at their own level: %v, want ErrInsufficientRank", err)
	}
	if err := create(mgr, role.HierarchyLevelAdmin, ""); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("manager creates above themselves: %v, want ErrInsufficientRank", err)
	}
	if err := create(mgr, 0, ""); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("level 0: %v, want ErrInsufficientRank", err)
	}
	if err := create(mgr, role.HierarchyLevelTeamLead, role.ID(awID(4040))); !errors.Is(err, authority.ErrRoleParentNotEligible) {
		t.Errorf("missing parent: %v, want ErrRoleParentNotEligible", err)
	}
	// a parent that is not strictly more senior than the child
	peer := w.customRole(t, "Peer", 40)
	if err := create(mgr, role.HierarchyLevelTeamLead, peer.ID()); !errors.Is(err, authority.ErrRoleParentNotEligible) {
		t.Errorf("parent at level 40 over a level-30 child: %v, want ErrRoleParentNotEligible", err)
	}
	if err := create(mgr, role.HierarchyLevelTeamLead, w.manager.ID()); err != nil {
		t.Errorf("manager creates a team-lead-level role under the manager role: %v", err)
	}
}

func TestUpdateRole_PolicyDecides(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	r := w.customRole(t, "Custom", 60)
	mgrM := w.member(t, w.manager)
	mgr := actorAs(t, mgrM.ID(), authority.RankManager)
	up := func(a authority.Actor, id role.ID, name string, level int) error {
		return h.update.Handle(t.Context(), command.UpdateRoleCommand{TenantID: awTenant, RoleID: id, Name: name, HierarchyLevel: level, Actor: a})
	}
	if err := up(mgr, r.ID(), "", role.HierarchyLevelAdmin); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("re-level above the actor: %v, want ErrInsufficientRank", err)
	}
	if r.HierarchyLevel() != 60 {
		t.Errorf("level changed to %d by a refused call", r.HierarchyLevel())
	}
	if err := up(superActor(t), w.owner.ID(), "Pwned Owner", -1); !errors.Is(err, role.ErrSystemDefault) {
		t.Errorf("super user renames a system role: %v, want ErrSystemDefault", err)
	}
	if got := w.owner.Name(); got != role.SystemRoles.Tenant.CompanyOwner {
		t.Errorf("system role renamed to %q", got)
	}
	if err := up(mgr, r.ID(), "Renamed", 70); err != nil {
		t.Fatalf("manager renames and re-levels a role below them: %v", err)
	}
	if r.Name() != "Renamed" || r.HierarchyLevel() != 70 {
		t.Errorf("role = %q at %d, want Renamed at 70", r.Name(), r.HierarchyLevel())
	}
	if err := up(w.adminActor(t), role.ID(awID(404)), "x", -1); !errors.Is(err, command.ErrRoleNotFound) {
		t.Errorf("unknown role: %v, want ErrRoleNotFound", err)
	}
}

func TestRolePermissions_PolicyDecides(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	custom := w.customRole(t, "Custom", 60, p.Crm.Leads.Read, p.Crm.Leads.Manage)
	mgrM := w.member(t, w.manager)
	mgr := actorAs(t, mgrM.ID(), authority.RankManager, p.Crm.Leads.Read, p.Crm.Leads.ReadAll)

	// the Company Owner role is immutable for every actor, whatever they hold
	for name, err := range map[string]error{
		"admin revokes tenant.admin": h.revoke.Handle(ctx, command.RevokeRolePermissionCommand{TenantID: awTenant, RoleID: w.owner.ID(), PermissionName: p.Meta.TenantAdmin, Actor: w.adminActor(t)}),
		"super revokes tenant.admin": h.revoke.Handle(ctx, command.RevokeRolePermissionCommand{TenantID: awTenant, RoleID: w.owner.ID(), PermissionName: p.Meta.TenantAdmin, Actor: superActor(t)}),
		"admin PUT []":               h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: w.owner.ID(), PermissionNames: []string{}, Actor: w.adminActor(t)}),
		"super PUT []":               h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: w.owner.ID(), PermissionNames: []string{}, Actor: superActor(t)}),
		"super grants":               h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: w.owner.ID(), PermissionName: p.Crm.Leads.Read, Actor: superActor(t)}),
		"super deletes":              h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: w.owner.ID(), Actor: superActor(t)}),
	} {
		if !errors.Is(err, role.ErrSystemDefault) {
			t.Errorf("%s: %v, want ErrSystemDefault", name, err)
		}
	}
	if !w.owner.HasPermission(permission.FromConstant(p.Meta.TenantAdmin)) {
		t.Fatal("Company Owner lost tenant.admin")
	}
	// a manager cannot confer what they do not hold, nor remove what they do not hold
	if err := h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionName: p.Crm.Leads.Assign, Actor: mgr}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("grant unheld: %v, want ErrGrantExceedsAuthority", err)
	}
	if err := h.revoke.Handle(ctx, command.RevokeRolePermissionCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionName: p.Crm.Leads.Manage, Actor: mgr}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("revoke unheld: %v, want ErrGrantExceedsAuthority", err)
	}
	if err := h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionNames: []string{}, Actor: mgr}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("empty the role (removes unheld crm.leads.manage): %v, want ErrGrantExceedsAuthority", err)
	}
	if got := len(custom.Permissions()); got != 2 {
		t.Errorf("refused calls changed the role: %d permissions, want 2", got)
	}
	if err := h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: mgr}); err != nil {
		t.Errorf("grant held: %v", err)
	}
	if err := h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionNames: []string{"identity.totally.fake"}, Actor: mgr}); !errors.Is(err, command.ErrPermissionUnknown) {
		t.Errorf("unknown name: %v, want ErrPermissionUnknown", err)
	}
}

// ADR 0073: deactivating asks exactly what deleting asked (authority and ceiling first, then the
// role-in-use rule), keeps every assignment (nothing is deleted), and reactivating asks that authority plus a durable hold of every permission
// (MayReactivateRole) because it gives the permissions back to every holder.
func TestDeactivateRole_RoleInUseAndCeiling(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()

	carrier := w.customRole(t, "Carries Admin", 60, p.Meta.TenantAdmin)
	noAdmin := actorAs(t, w.member(t, w.admin).ID(), authority.RankAdmin, p.Crm.Leads.Read)
	if err := h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: carrier.ID(), Actor: noAdmin}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("Admin without tenant.admin deletes a role carrying it: %v, want ErrGrantExceedsAuthority", err)
	}
	if !carrier.IsActive() {
		t.Fatal("role deactivated by a refused call")
	}

	custom := w.customRole(t, "Held", 60)
	active := w.member(t, custom)
	inactive := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{custom.ID(), w.exec.ID()}, Status: membership.StatusLeft})
	admin := w.adminActor(t)
	err := h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: admin})
	var inUse *command.RoleInUseError
	if !errors.Is(err, command.ErrRoleInUse) || !errors.As(err, &inUse) || inUse.ActiveHolders != 1 || inUse.Holders != 2 || len(inUse.HolderNames) != 2 {
		t.Fatalf("deactivate with an active and a departed holder: %v, want RoleInUseError with 2 holders (1 active) and their names", err)
	}
	if !custom.IsActive() || len(inactive.RoleAssignments()) != 2 {
		t.Fatalf("a refused deactivation changed state: active=%v inactive roles=%v", custom.IsActive(), inactive.RoleAssignments())
	}

	// the active holder moves on; the INACTIVE holder still holds the role, which refuses the delete too
	// (owner ruling 2026-11-25: a role is deleted only when nobody holds it)
	if err := w.members.UpdateByID(ctx, awTenant, active.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.RevokeRole(custom.ID(), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	err = h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: admin})
	if !errors.As(err, &inUse) || inUse.Holders != 1 || inUse.ActiveHolders != 0 {
		t.Fatalf("deactivate with only an inactive holder: %v, want RoleInUseError with 1 holder, 0 active", err)
	}
	if !custom.IsActive() {
		t.Fatal("role deactivated by a refused call")
	}
	// nobody holds it any more
	if err := w.members.UpdateByID(ctx, awTenant, inactive.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.RevokeRole(custom.ID(), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: admin}); err != nil {
		t.Fatalf("deactivate with no holder: %v", err)
	}
	if custom.IsActive() {
		t.Error("role not deactivated")
	}
	// Idempotent: deactivating an inactive role is a no-op.
	if err := h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: admin}); err != nil {
		t.Fatalf("second deactivate: %v", err)
	}

	// Reactivating asks the same authority (it gives the role's permissions back to every holder).
	if err := h.react.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID()}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("reactivate with a zero actor: %v, want ErrNoAuthority", err)
	}
	if custom.IsActive() {
		t.Fatal("role reactivated by a refused call")
	}
	if err := h.react.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: admin}); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	if !custom.IsActive() {
		t.Error("role not reactivated")
	}
	if err := h.react.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: admin}); err != nil {
		t.Fatalf("second reactivate: %v", err)
	}
}

func TestReactivateRole_CeilingAppliesLikeDeactivate(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	carrier := w.customRole(t, "Carries Admin", 60, p.Meta.TenantAdmin)
	if err := carrier.Deactivate("p", testNow); err != nil {
		t.Fatal(err)
	}
	noAdmin := actorAs(t, w.member(t, w.admin).ID(), authority.RankAdmin, p.Crm.Leads.Read)
	if err := h.react.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: carrier.ID(), Actor: noAdmin}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("an Administrator without tenant.admin reactivates a role carrying it: %v, want ErrGrantExceedsAuthority", err)
	}
	if carrier.IsActive() {
		t.Fatal("role reactivated by a refused call")
	}
}

func TestSetRoleParent_PolicyDecides(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	admin := w.adminActor(t)
	child := w.customRole(t, "Child", 60)
	peer := w.customRole(t, "Peer", 60)
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: child.ID(), NewParentID: peer.ID(), Actor: admin}); !errors.Is(err, authority.ErrRoleParentNotEligible) {
		t.Errorf("equal-level parent: %v, want ErrRoleParentNotEligible", err)
	}
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: child.ID(), NewParentID: role.ID(awID(404)), Actor: admin}); !errors.Is(err, authority.ErrRoleParentNotEligible) {
		t.Errorf("missing parent: %v, want ErrRoleParentNotEligible", err)
	}
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: w.owner.ID(), NewParentID: w.exec.ID(), Actor: superActor(t)}); !errors.Is(err, role.ErrSystemDefault) {
		t.Errorf("edit a system role's parent: %v, want ErrSystemDefault", err)
	}
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: child.ID(), NewParentID: w.manager.ID(), Actor: admin}); err != nil {
		t.Fatalf("senior parent: %v", err)
	}
	got, err := h.edges.GetActiveByChild(ctx, awTenant, child.ID())
	if err != nil || got.ParentRoleID() != w.manager.ID() {
		t.Fatalf("edge = %v, %v; want parent %s", got, err, w.manager.ID())
	}
	// replace, then clear
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: child.ID(), NewParentID: w.teamLead.ID(), Actor: admin}); err != nil {
		t.Fatalf("replace parent: %v", err)
	}
	if got, _ := h.edges.GetActiveByChild(ctx, awTenant, child.ID()); got == nil || got.ParentRoleID() != w.teamLead.ID() {
		t.Errorf("edge after replace = %v, want parent %s", got, w.teamLead.ID())
	}
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: child.ID(), Reason: "promotion to root role for org restructure", Actor: admin}); err != nil {
		t.Fatalf("clear parent: %v", err)
	}
	if _, err := h.edges.GetActiveByChild(ctx, awTenant, child.ID()); !errors.Is(err, rolehierarchy.ErrEdgeNotFound) {
		t.Errorf("edge after clear: %v, want ErrEdgeNotFound", err)
	}
	// self reference is refused by the aggregate (the child is not "more senior than itself" either)
	if err := h.parent.Handle(ctx, command.SetRoleParentCommand{TenantID: awTenant, RoleID: child.ID(), NewParentID: child.ID(), Actor: admin}); err == nil {
		t.Error("self-parent accepted")
	}
}

func TestCreateRole_InputAndEdgeErrors(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	admin := w.adminActor(t)
	h := w.roleHandlers()
	if _, err := h.create.Handle(t.Context(), command.CreateRoleCommand{Name: "Sales Lead", HierarchyLevel: 40, Actor: admin}); err == nil {
		t.Error("zero tenant accepted")
	}
	if _, err := h.create.Handle(t.Context(), command.CreateRoleCommand{TenantID: awTenant, Name: "", HierarchyLevel: 40, Actor: admin}); !errors.Is(err, role.ErrInvalid) {
		t.Errorf("empty name: %v, want role.ErrInvalid", err)
	}
	if _, err := h.create.Handle(t.Context(), command.CreateRoleCommand{TenantID: awTenant, Name: "Sales Lead", HierarchyLevel: 9999, Actor: admin}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("level 9999: %v, want ErrInsufficientRank", err)
	}
	w.customRole(t, "Sales Manager Two", 60)
	if _, err := h.create.Handle(t.Context(), command.CreateRoleCommand{TenantID: awTenant, Name: "Sales Manager Two", HierarchyLevel: 50, Actor: admin}); !errors.Is(err, command.ErrRoleNameTaken) {
		t.Errorf("duplicate name: %v, want ErrRoleNameTaken", err)
	}
	for i, injected := range []error{rolehierarchy.ErrCycle, rolehierarchy.ErrCrossTenant, rolehierarchy.ErrEdgeAlreadyExists} {
		edges := &failingEdgesRepo{FakeRepository: rolehierarchytest.NewFakeRepository(), addErr: injected}
		hh := w.roleHandlersWith(edges, fakeUoW{})
		_, err := hh.create.Handle(t.Context(), command.CreateRoleCommand{TenantID: awTenant, Name: "Child Role " + strconv.Itoa(i), HierarchyLevel: 70, ParentRoleID: w.manager.ID(), Actor: admin})
		if !errors.Is(err, injected) {
			t.Errorf("edge error %v: got %v", injected, err)
		}
	}
	hh := w.roleHandlersWith(newFakeEdgeRepo(), failingTxUoW{err: errBoom})
	if _, err := hh.create.Handle(t.Context(), command.CreateRoleCommand{TenantID: awTenant, Name: "Child Role", HierarchyLevel: 70, ParentRoleID: w.manager.ID(), Actor: admin}); !errors.Is(err, errBoom) {
		t.Errorf("tx error: %v, want errBoom in the chain", err)
	}
}

func TestRoleHandlers_WiringIsRequired(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	l := command.AuthorityLocker(w.lock)
	for name, fn := range map[string]func(){
		"create without edges": func() {
			command.NewCreateRoleHandler(fakeUoW{}, l, w.members, w.roles, anyPersons{}, nil, awClock, newRoleID, newEdgeID)
		},
		"set parent without edges": func() {
			command.NewSetRoleParentHandler(fakeUoW{}, l, w.members, w.roles, anyPersons{}, nil, awClock, newEdgeID)
		},
		"update without the lock": func() {
			command.NewUpdateRoleHandler(fakeUoW{}, nil, w.members, w.roles, anyPersons{}, logintest.NewFakeRepository(), testNewStamp, awClock)
		},
		"deactivate without memberships": func() {
			command.NewDeactivateRoleHandler(fakeUoW{}, l, nil, w.roles, anyPersons{}, logintest.NewFakeRepository(), testNewStamp, awClock)
		},
		"reactivate without memberships": func() {
			command.NewReactivateRoleHandler(fakeUoW{}, l, nil, w.roles, anyPersons{}, logintest.NewFakeRepository(), testNewStamp, awClock)
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}

// ----- test doubles ----------------------------------------------------------

// failingEdgesRepo overrides Add to inject rolehierarchy.Err* values.
type failingEdgesRepo struct {
	*rolehierarchytest.FakeRepository
	addErr error
}

func (r *failingEdgesRepo) Add(ctx context.Context, e *rolehierarchy.Edge) error {
	if r.addErr != nil {
		return r.addErr
	}
	return r.FakeRepository.Add(ctx, e)
}

// failingTxUoW returns a fixed error from WithinTx (tx-error scenarios).
type failingTxUoW struct {
	err error
}

func (u failingTxUoW) WithinTx(_ context.Context, _ pg.TxScope, _ func(context.Context) error) error {
	return u.err
}

// ReactivateRoleHandler decides with MayReactivateRole (review G2j V-m1): giving an inactive role
// back is a conferral, so an actor who holds the role's permission only until a date is refused,
// while one who holds it durably is allowed. Mutant: the handler on MayDeactivateRole passes both.
func TestReactivateRole_AConferralNeedsADurableHold(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	for name, c := range map[string]struct {
		expires time.Time
		wantErr error
	}{
		"durable hold of X":   {time.Time{}, nil},
		"X only until a date": {testNow.Add(time.Hour), authority.ErrGrantExceedsAuthority},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			w.next++
			inactive := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(w.next + 3000)), TenantID: awTenant, Name: "Inactive carries X", HierarchyLevel: 60, CreatedAt: testNow}, x)
			actorM := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID()},
				GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: c.expires}}})
			actor := actorAs(t, actorM.ID(), authority.RankManager, p.Roles.Manage, x)

			err := w.roleHandlers().react.Handle(t.Context(), command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: inactive.ID(), Actor: actor})
			if !errors.Is(err, c.wantErr) && (c.wantErr != nil || err != nil) {
				t.Fatalf("reactivate: %v, want %v", err, c.wantErr)
			}
			if got := inactive.IsActive(); got != (c.wantErr == nil) {
				t.Fatalf("role active = %v after the call, want %v", got, c.wantErr == nil)
			}
		})
	}
}

// Owner ruling 2026-11-25 (ADR 0073 addendum): a deactivated role frees its name; bringing the old
// one back while a newer active role holds the name is a name conflict, not a raw unique violation.
func TestRoleNames_AreUniqueAmongActiveRolesOnly(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	admin := w.adminActor(t)

	old := w.customRole(t, "Area Manager", 60)
	if err := h.del.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: old.ID(), Actor: admin}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	// The name is free again: a new active role takes it.
	if _, err := h.create.Handle(ctx, command.CreateRoleCommand{TenantID: awTenant, Name: "Area Manager", HierarchyLevel: 60, Actor: admin}); err != nil {
		t.Fatalf("create with a deleted role's name: %v, want success", err)
	}
	// An active collision is still refused.
	if _, err := h.create.Handle(ctx, command.CreateRoleCommand{TenantID: awTenant, Name: "Area Manager", HierarchyLevel: 60, Actor: admin}); !errors.Is(err, command.ErrRoleNameTaken) {
		t.Fatalf("create with an active role's name: %v, want ErrRoleNameTaken", err)
	}
	// Reactivating the old one now collides.
	if err := h.react.Handle(ctx, command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: old.ID(), Actor: admin}); !errors.Is(err, command.ErrRoleNameTaken) {
		t.Fatalf("reactivate over a taken name: %v, want ErrRoleNameTaken", err)
	}
}

// Hierarchy round 5, commit 1 at the command level: the holders are loaded once
// per command with a fixed number of reads, every active holder's stamp ends in
// the same transaction when the definition of a role changed, and a rename
// touches no holder.

const roleStampReason = "role_definition_changed"

// holdersOf gives a custom role n active holders plus one inactive holder.
func (w *authzWorld) holdersOf(t *testing.T, r *role.Role, n int) {
	t.Helper()
	for range n {
		w.member(t, r, w.exec)
	}
	w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{r.ID()}, Status: membership.StatusInactive})
}

func TestRoleEdits_RotateEveryActiveHolderOnceAndRenameRotatesNone(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	admin := w.adminActor(t)
	r := w.customRole(t, "Shared", 60, p.Crm.Leads.Read)
	w.holdersOf(t, r, 3) // 3 active + 1 inactive holder

	steps := []struct {
		name string
		do   func() error
		want int
	}{
		{"rename only", func() error {
			return h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), Name: "Shared v2", HierarchyLevel: -1, Actor: admin})
		}, 0},
		{"a no-op grant (already held)", func() error {
			return h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: p.Crm.Leads.Read, Actor: admin})
		}, 0},
		{"a real grant", func() error {
			return h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: admin})
		}, 3},
		{"a revoke", func() error {
			return h.revoke.Handle(ctx, command.RevokeRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: admin})
		}, 3},
		{"a replace that changes the set", func() error {
			return h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: r.ID(), PermissionNames: []string{p.Crm.Leads.Assign}, Actor: admin})
		}, 3},
		{"a replace with the same set", func() error {
			return h.replace.Handle(ctx, command.ReplaceRolePermissionsCommand{TenantID: awTenant, RoleID: r.ID(), PermissionNames: []string{p.Crm.Leads.Assign}, Actor: admin})
		}, 0},
		{"a re-level", func() error {
			return h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 70, Actor: admin})
		}, 3},
		{"a re-level to the same level", func() error {
			return h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 70, Actor: admin})
		}, 0},
		{"a rename together with a re-level", func() error {
			return h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), Name: "Shared v3", HierarchyLevel: 75, Actor: admin})
		}, 3},
	}
	for _, s := range steps {
		before := len(w.rotations)
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		got := w.rotations[before:]
		if len(got) != s.want {
			t.Errorf("%s rotated %d stamps, want %d", s.name, len(got), s.want)
		}
		for _, reason := range got {
			if reason != roleStampReason {
				t.Errorf("%s: rotation reason %q, want %q", s.name, reason, roleStampReason)
			}
		}
	}
}

func TestRoleEdits_RefusedEditsRotateNothingAndChangeNothing(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	r := w.customRole(t, "Shared", 30, p.Crm.Leads.Read)
	peer := w.member(t, w.manager, r)
	w.holdersOf(t, r, 2)
	mgr := actorAs(t, w.member(t, w.manager).ID(), authority.RankManager, p.Crm.Leads.Read, p.Crm.Leads.ReadAll)
	_ = peer

	err := h.grant.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: mgr})
	if !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("manager edits a role a peer manager holds: %v, want ErrInsufficientRank", err)
	}
	if len(w.rotations) != 0 || len(r.Permissions()) != 1 {
		t.Errorf("a refused edit changed state: %d rotations, %d permissions", len(w.rotations), len(r.Permissions()))
	}
}

func TestRoleEdits_ReLevelIsRefusedWhenItBreaksAReportingLine(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h := w.roleHandlers()
	ctx := t.Context()
	admin := w.adminActor(t)
	r := w.customRole(t, "Exec2", 50)
	boss := w.member(t, w.manager)
	holder := w.memberReporting(t, boss.ID(), r)
	mate := w.memberReporting(t, holder.ID(), w.customRole(t, "Junior", 60))
	_ = mate

	err := h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 20, Actor: admin})
	if !errors.Is(err, authority.ErrRoleLevelBreaksReporting) {
		t.Fatalf("re-level to the manager's own level: %v, want ErrRoleLevelBreaksReporting", err)
	}
	err = h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 60, Actor: admin})
	if !errors.Is(err, authority.ErrRoleLevelBreaksReporting) {
		t.Fatalf("re-level to the level of the holder's own report: %v, want ErrRoleLevelBreaksReporting", err)
	}
	if r.HierarchyLevel() != 50 || len(w.rotations) != 0 {
		t.Errorf("refused re-levels changed state: level %d, %d rotations", r.HierarchyLevel(), len(w.rotations))
	}
	if err := h.update.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 55, Actor: admin}); err != nil {
		t.Fatalf("re-level that keeps both lines ordered: %v", err)
	}
}

// ----- the cost bound ----------------------------------------------------------

type tallyCounts map[string]int

type tallyMembers struct {
	membership.Repository
	n tallyCounts
}

func (c tallyMembers) ListHoldingRole(ctx context.Context, tid tenancy.ID, id role.ID) ([]*membership.Membership, error) {
	c.n["members.ListHoldingRole"]++
	return c.Repository.ListHoldingRole(ctx, tid, id)
}

func (c tallyMembers) ListReportingLinks(ctx context.Context, tid tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error) {
	c.n["members.ListReportingLinks"]++
	got, err := c.Repository.ListReportingLinks(ctx, tid, ids)
	c.n["members.ListReportingLinks.rows"] += len(got)
	return got, err
}

func (c tallyMembers) ListForTenant(ctx context.Context, tid tenancy.ID) ([]*membership.Membership, error) {
	c.n["members.ListForTenant"]++
	return c.Repository.ListForTenant(ctx, tid)
}

func (c tallyMembers) GetByIDs(ctx context.Context, tid tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error) {
	c.n["members.GetByIDs"]++
	return c.Repository.GetByIDs(ctx, tid, ids)
}

func (c tallyMembers) GetByID(ctx context.Context, tid tenancy.ID, id memberid.ID) (*membership.Membership, error) {
	c.n["members.GetByID"]++
	return c.Repository.GetByID(ctx, tid, id)
}

type tallyRoles struct {
	role.Repository
	n tallyCounts
}

func (c tallyRoles) GetByIDsIncludingInactive(ctx context.Context, tid tenancy.ID, ids []role.ID) ([]*role.Role, error) {
	c.n["roles.GetByIDsIncludingInactive"]++
	return c.Repository.GetByIDsIncludingInactive(ctx, tid, ids)
}

type tallyPersons struct {
	person.Repository
	n tallyCounts
}

func (c tallyPersons) GetByID(ctx context.Context, id person.ID) (*person.Person, error) {
	c.n["persons.GetByID"]++
	return c.Repository.GetByID(ctx, id)
}

func (c tallyPersons) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	c.n["persons.GetByIDs"]++
	return c.Repository.GetByIDs(ctx, ids)
}

func (c tallyPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	c.n["persons.UpdateByID"]++
	return c.Repository.UpdateByID(ctx, id, fn)
}

// TestRoleEdits_HolderReadsDoNotGrowWithTheNumberOfHolders runs the same edit
// over 3 and over 30 holders and compares the repository calls. The stated
// bound: the holders and what the policy needs about them cost a FIXED number of
// calls (one membership list, one role read, one person read; a re-level adds one
// targeted read of the holders' reporting neighbours); the stamp rotation is
// one login write per ACTIVE holder, which the per-login security-stamp event
// requires (ADR 0079 amendment), and nothing else scales. A re-level adds ONE targeted read of the
// holders' managers and direct reports (ListReportingLinks); the rows it returns
// are the holders' reporting lines (here one manager), not the tenant: 40
// unrelated members sit in the tenant and are never read.
func TestRoleEdits_HolderReadsDoNotGrowWithTheNumberOfHolders(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	run := func(holders int, relevel bool) tallyCounts {
		w := newAuthzWorld(t)
		n := tallyCounts{}
		l := command.AuthorityLocker(w.lock)
		pers := tallyPersons{Repository: anyPersons{}, n: n}
		mem := tallyMembers{Repository: w.members, n: n}
		rol := tallyRoles{Repository: w.roles, n: n}
		admin := w.adminActor(t)
		r := w.customRole(t, "Shared", 60, p.Crm.Leads.Read)
		boss := w.member(t, w.manager)
		for range holders {
			w.memberReporting(t, boss.ID(), r, w.exec)
		}
		w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{r.ID()}, Status: membership.StatusInactive})
		for range 40 { // unrelated members: the tenant is bigger than the holders' lines
			w.member(t, w.exec)
		}
		lg := w.recordingLogins()
		clear(n) // count the command only
		ctx := t.Context()
		if relevel {
			h := command.NewUpdateRoleHandler(fakeUoW{}, l, mem, rol, pers, lg, testNewStamp, awClock)
			if err := h.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 70, Actor: admin}); err != nil {
				t.Fatalf("re-level over %d holders: %v", holders, err)
			}
		} else {
			h := command.NewGrantRolePermissionHandler(fakeUoW{}, l, mem, rol, pers, lg, testNewStamp, awClock)
			if err := h.Handle(ctx, command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: r.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: admin}); err != nil {
				t.Fatalf("grant over %d holders: %v", holders, err)
			}
		}
		if got := len(w.rotations); got != holders || n["persons.UpdateByID"] != 0 {
			t.Errorf("%d holders: %d stamp rotations, %d person writes, want one rotation per active holder and no person write", holders, got, n["persons.UpdateByID"])
		}
		return n
	}
	for _, relevel := range []bool{false, true} {
		small, large := run(3, relevel), run(30, relevel)
		for _, name := range []string{"members.ListHoldingRole", "members.ListForTenant", "members.ListReportingLinks", "members.ListReportingLinks.rows", "members.GetByID", "roles.GetByIDsIncludingInactive", "persons.GetByID", "persons.GetByIDs"} {
			if small[name] != large[name] {
				t.Errorf("relevel=%v: %s = %d over 3 holders but %d over 30: it must not grow per holder", relevel, name, small[name], large[name])
			}
		}
		want := map[string]int{"members.ListHoldingRole": 1, "members.ListForTenant": 0, "persons.GetByIDs": 1, "members.ListReportingLinks": 0}
		if relevel {
			want["members.ListReportingLinks"], want["members.ListReportingLinks.rows"] = 1, 1 // the one manager, not the 40 bystanders
		}
		for name, v := range want {
			if large[name] != v {
				t.Errorf("relevel=%v: %s = %d, want %d", relevel, name, large[name], v)
			}
		}
	}
}

// Hierarchy round 6: owners may edit a custom role they hold themself, and an
// INACTIVE holder still counts for the holders rule, while only ACTIVE holders
// have their stamp rotated.
func TestRoleEdits_OwnersEditTheirOwnRoleAndInactiveHoldersCount(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	t.Run("a sole owner edits a custom role they hold", func(t *testing.T) {
		t.Parallel()
		w := newAuthzWorld(t)
		custom := w.customRole(t, "Owner Extra", 60, p.Crm.Leads.Read)
		owner := w.member(t, w.owner, custom)
		actor := actorAs(t, owner.ID(), authority.RankOwner, tenantAdminEffective()...)
		h := w.roleHandlers()
		if err := h.grant.Handle(t.Context(), command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: actor}); err != nil {
			t.Fatalf("owner grants on a role they hold: %v", err)
		}
		if len(w.rotations) != 1 {
			t.Errorf("the owner's own stamp rotated %d times, want 1 (the role changed for its holder)", len(w.rotations))
		}
	})
	t.Run("a manager is refused when the only senior holder is inactive, and nobody is rotated", func(t *testing.T) {
		t.Parallel()
		w := newAuthzWorld(t)
		custom := w.customRole(t, "Shared", 60, p.Crm.Leads.Read)
		w.memberSnap(t, membership.Snapshot{Status: membership.StatusInactive, RoleAssignments: []role.ID{custom.ID(), w.admin.ID()}})
		w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{custom.ID()}})
		mgr := w.member(t, w.manager)
		actor := actorAs(t, mgr.ID(), authority.RankManager, p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Update, p.Roles.Approve)
		err := w.roleHandlers().grant.Handle(t.Context(), command.GrantRolePermissionCommand{TenantID: awTenant, RoleID: custom.ID(), PermissionName: p.Crm.Leads.ReadAll, Actor: actor})
		if !isErr(err, authority.ErrInsufficientRank) {
			t.Fatalf("err = %v, want ErrInsufficientRank (an inactive senior holder still counts)", err)
		}
		if len(w.rotations) != 0 {
			t.Errorf("a refused edit rotated %v", w.rotations)
		}
	})
}

// namedPersons gives every person a display name derived from the id, with ties (two people per name),
// so the order of the names a refusal carries is decided by the name and then the id, not by the
// order the repository happens to return holders in.
type namedPersons struct{ anyPersons }

func nameOf(id person.ID) string {
	s := string(id)
	n, _ := strconv.Atoi(strings.TrimLeft(s[len(s)-12:], "0"))
	return fmt.Sprintf("Name%04d", (10000-n)/2)
}

func (namedPersons) GetByIDs(_ context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	out := make(map[person.ID]*person.Person, len(ids))
	for _, id := range ids {
		addr, err := email.New(strings.ReplaceAll(string(id), "-", "") + "@authz.test")
		if err != nil {
			return nil, err
		}
		p, err := person.New(id, addr, nameOf(id), "Holder", testNow)
		if err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, nil
}

// role_in_use.holder_names is the first five holders by display name, then person id: stable across
// calls and across repository order (G2k M4).
func TestDeactivateRole_HolderNamesAreInAStableOrder(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	l := command.AuthorityLocker(w.lock)
	del := command.NewDeactivateRoleHandler(fakeUoW{}, l, w.members, w.roles, namedPersons{}, logintest.NewFakeRepository(), testNewStamp, awClock)
	custom := w.customRole(t, "Held by many", 60)
	var ids []person.ID
	for range 9 {
		ids = append(ids, w.member(t, custom).PersonID())
	}
	slices.SortFunc(ids, func(a, b person.ID) int {
		if c := strings.Compare(nameOf(a), nameOf(b)); c != 0 {
			return c
		}
		return strings.Compare(string(a), string(b))
	})
	want := make([]string, 0, command.MaxRoleInUseHolderNames)
	for _, id := range ids[:command.MaxRoleInUseHolderNames] {
		want = append(want, nameOf(id)+" Holder")
	}
	for range 3 {
		err := del.Handle(t.Context(), command.ChangeRoleStatusCommand{TenantID: awTenant, RoleID: custom.ID(), Actor: w.adminActor(t)})
		var inUse *command.RoleInUseError
		if !errors.As(err, &inUse) || inUse.Holders != 9 {
			t.Fatalf("deactivate: %v, want RoleInUseError with 9 holders", err)
		}
		if !slices.Equal(inUse.HolderNames, want) {
			t.Fatalf("holder_names = %v, want %v", inUse.HolderNames, want)
		}
	}
}
