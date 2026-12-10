package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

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

func (c tallyMembers) ListHoldingRole(ctx context.Context, tid tenant.ID, id role.ID) ([]*membership.Membership, error) {
	c.n["members.ListHoldingRole"]++
	return c.Repository.ListHoldingRole(ctx, tid, id)
}

func (c tallyMembers) ListReportingLinks(ctx context.Context, tid tenant.ID, ids []membership.ID) ([]*membership.Membership, error) {
	c.n["members.ListReportingLinks"]++
	got, err := c.Repository.ListReportingLinks(ctx, tid, ids)
	c.n["members.ListReportingLinks.rows"] += len(got)
	return got, err
}

func (c tallyMembers) ListForTenant(ctx context.Context, tid tenant.ID) ([]*membership.Membership, error) {
	c.n["members.ListForTenant"]++
	return c.Repository.ListForTenant(ctx, tid)
}

func (c tallyMembers) GetByIDs(ctx context.Context, tid tenant.ID, ids []membership.ID) ([]*membership.Membership, error) {
	c.n["members.GetByIDs"]++
	return c.Repository.GetByIDs(ctx, tid, ids)
}

func (c tallyMembers) GetByID(ctx context.Context, tid tenant.ID, id membership.ID) (*membership.Membership, error) {
	c.n["members.GetByID"]++
	return c.Repository.GetByID(ctx, tid, id)
}

type tallyRoles struct {
	role.Repository
	n tallyCounts
}

func (c tallyRoles) GetByIDsIncludingInactive(ctx context.Context, tid tenant.ID, ids []role.ID) ([]*role.Role, error) {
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
			h := command.NewUpdateRoleHandler(fakeUoW{}, l, mem, rol, pers, lg, awClock)
			if err := h.Handle(ctx, command.UpdateRoleCommand{TenantID: awTenant, RoleID: r.ID(), HierarchyLevel: 70, Actor: admin}); err != nil {
				t.Fatalf("re-level over %d holders: %v", holders, err)
			}
		} else {
			h := command.NewGrantRolePermissionHandler(fakeUoW{}, l, mem, rol, pers, lg, awClock)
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
