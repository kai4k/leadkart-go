//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the package-level
//   `task ci:test:int -timeout=15m` bounds execution.
//
// arch-test:parallel-safe — the test seeds its own tenant, persons (unique emails), roles and
//   memberships; every read is bound to that tenant by row-level security.

// Review FA-I4 over a real database: the Home's approvals summary counts exactly the requests the
// authority policy lets the caller decide. Its count and rows come from ONE statement that applies
// authority.Actor.MayDeny in SQL; the approver queue applies the policy itself to every request.
// For every kind of decider, over a cast holding every rank case (a higher and an equal rank, a
// mixed role set, a stray level-0 role, no role, only an inactive role, a requester who left, a
// manager who left between a requester and the decider), the two agree request for request.

package command_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestOldestDecidable_CountIsTheQueueTheSQLAndThePolicyAgree(t *testing.T) {
	t.Parallel()
	pool := startWiredPostgres(t)
	tx := pg.NewTransactor(pool)
	tenants, persons := adapters.NewTenantRepository(pool, tx), adapters.NewPersonRepository(pool, tx)
	roles, members := adapters.NewRoleRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	reqs := adapters.NewPermissionRequestRepository(pool, tx)
	ctx := t.Context()
	base := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return base.Add(time.Hour) }
	p := permission.IdentityPermissions

	full := ids.NewV7().String()
	sl, err := slug.New("fa4-" + full[len(full)-8:])
	require.NoError(t, err)
	adminMail, err := email.New("owner@fa4.example.test")
	require.NoError(t, err)
	tn, err := tenant.New(tenant.ID(ids.NewV7().String()), sl, "FA4 Pharma Pvt Ltd", "FA4", adminMail, base)
	require.NoError(t, err)
	require.NoError(t, tenants.Add(ctx, tn))
	tid := tn.ID()

	mkRole := func(name string, system bool, level int, active bool, perms ...string) *role.Role {
		ps := make([]*permission.Permission, 0, len(perms))
		for _, n := range perms {
			ps = append(ps, permission.FromConstant(n))
		}
		r := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(ids.NewV7().String()), TenantID: tid, Name: name,
			IsSystemDefault: system, HierarchyLevel: level, Permissions: ps, CreatedAt: base, IsActive: true})
		require.NoError(t, roles.Add(ctx, r))
		if !active { // a role is created live and deactivated later, as the route does
			require.NoError(t, roles.UpdateByID(ctx, tid, r.ID(), func(x *role.Role) (bool, error) {
				return true, x.Deactivate("fa4-test", base)
			}))
		}
		return r
	}
	ownerR := mkRole(role.SystemRoles.Tenant.CompanyOwner, true, 0, true, p.Meta.TenantAdmin)
	adminR := mkRole(role.SystemRoles.Tenant.Administrator, false, 10, true, p.Meta.TenantAdmin)
	mgrR := mkRole(role.SystemRoles.Tenant.SalesManager, false, 20, true, p.Roles.Approve, p.Crm.Leads.Read)
	execR := mkRole(role.SystemRoles.Tenant.SalesExecutive, false, 50, true, p.Crm.Leads.Read)
	strayR := mkRole("Stray Level Zero", false, 0, true) // authority.levelOf ranks it as the user tier
	goneAdminR := mkRole("Former Admin Role", false, 10, false)

	hash, err := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$c2FsdHkx$abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
	require.NoError(t, err)
	n := 0
	mk := func(rs ...*role.Role) *membership.Membership {
		n++
		addr, err := email.New(fmt.Sprintf("m%d-%s@fa4.example.test", n, full[len(full)-8:]))
		require.NoError(t, err)
		per, err := person.New(person.ID(ids.NewV7().String()), addr, "Member", fmt.Sprintf("No %d", n), hash, base)
		require.NoError(t, err)
		require.NoError(t, persons.Add(ctx, per))
		rids := make([]role.ID, 0, len(rs))
		for _, r := range rs {
			rids = append(rids, r.ID())
		}
		m := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(ids.NewV7().String()), PersonID: per.ID(),
			TenantID: tid, Status: membership.StatusActive, JoinedAt: base, RoleAssignments: rids})
		require.NoError(t, members.Add(ctx, m))
		return m
	}
	reportTo := func(m, mgr *membership.Membership) {
		require.NoError(t, members.UpdateByID(ctx, tid, m.ID(), func(x *membership.Membership) (bool, error) {
			return true, x.AssignManager(mgr.ID(), base)
		}))
	}
	minute := 0
	whose := map[permissionrequest.ID]string{}
	file := func(who string, m *membership.Membership, perm string) {
		minute++
		r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tid, m.ID(), permission.FromConstant(perm), 7, "needed for the quarterly close", base.Add(time.Duration(minute)*time.Minute))
		require.NoError(t, err)
		require.NoError(t, reqs.Add(ctx, r))
		whose[r.ID()] = who
	}

	owner, admin, peerAdmin := mk(ownerR), mk(adminR), mk(adminR)
	mgr, peerMgr, leftMgr := mk(mgrR), mk(mgrR), mk(mgrR)
	mixed, exec, viaLeft := mk(execR, adminR), mk(execR), mk(execR)
	stray, noRole, goneRole, leaver := mk(strayR), mk(), mk(goneAdminR), mk(execR)
	for _, m := range []*membership.Membership{peerMgr, leftMgr, exec, stray, noRole, goneRole} {
		reportTo(m, mgr)
	}
	reportTo(viaLeft, leftMgr)
	// The oldest wait for members few may decide; the decidable ones wait behind them.
	for _, f := range []struct {
		who string
		m   *membership.Membership
	}{
		{"owner", owner}, {"peer admin", peerAdmin}, {"mixed", mixed}, {"admin", admin}, {"peer manager", peerMgr},
		{"manager who left", leftMgr}, {"manager", mgr}, {"exec", exec}, {"via the manager who left", viaLeft},
		{"stray level zero", stray}, {"no role", noRole}, {"only an inactive role", goneRole}, {"leaver", leaver},
	} {
		file(f.who, f.m, p.Crm.Leads.ReadAll)
	}
	file("exec, again", exec, p.Crm.Leads.Assign)
	for _, m := range []*membership.Membership{leftMgr, leaver} {
		require.NoError(t, members.UpdateByID(ctx, tid, m.ID(), func(x *membership.Membership) (bool, error) {
			return true, x.MarkLeft("left the company", membership.HandoverPlan{}, base)
		}))
	}

	oldest := command.NewOldestDecidablePermissionRequestsHandler(tx, reqs, members, roles, persons, now)
	queue := command.NewListDecidablePermissionRequestsHandler(tx, reqs, members, roles, persons, now)
	actor := func(m *membership.Membership, rank authority.Rank, perms ...string) authority.Actor {
		r := rank.Int()
		a, err := authority.NewActor(authority.ActorInput{MembershipID: m.ID(), TenantID: tid, Rank: &r, EffectivePermissions: perms})
		require.NoError(t, err)
		return a
	}
	tenantAdmin := []string{p.Meta.TenantAdmin}
	for _, perm := range permission.All() {
		if permission.ImpliedByTenantAdmin(perm.Name()) {
			tenantAdmin = append(tenantAdmin, perm.Name())
		}
	}
	superRank := authority.RankOwner.Int()
	super, err := authority.NewActor(authority.ActorInput{MembershipID: membership.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), Rank: &superRank, IsSuperUser: true})
	require.NoError(t, err)

	everyone := []string{"owner", "peer admin", "mixed", "admin", "peer manager", "manager who left", "manager", "exec",
		"via the manager who left", "stray level zero", "no role", "only an inactive role", "leaver", "exec, again"}
	without := func(drop ...string) []string {
		return slices.DeleteFunc(slices.Clone(everyone), func(s string) bool { return slices.Contains(drop, s) })
	}
	for name, c := range map[string]struct {
		a    authority.Actor
		want []string
	}{
		// everyone but themself
		"owner": {actor(owner, authority.RankOwner, tenantAdmin...), without("owner")},
		// never the owner, the peer admin, the member who also holds an admin role, nor themself
		"administrator": {actor(admin, authority.RankAdmin, tenantAdmin...), without("owner", "peer admin", "mixed", "admin")},
		// only their reports (through the manager who left too) below their rank: never the peer
		// manager, nor the manager who left (both of their rank)
		"manager": {actor(mgr, authority.RankManager, p.Roles.Approve, p.Crm.Leads.Read),
			[]string{"exec", "via the manager who left", "stray level zero", "no role", "only an inactive role", "exec, again"}},
		// an exempt actor: rank does not bind
		"super user": {super, everyone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // reads only, in the parent's tenant
			res, err := oldest.Handle(ctx, command.OldestDecidablePermissionRequestsQuery{TenantID: tid, Actor: c.a, Rows: 50})
			require.NoError(t, err)
			page, err := queue.Handle(ctx, command.ListDecidablePermissionRequestsQuery{TenantID: tid, Actor: c.a, PageSize: 50})
			require.NoError(t, err)
			require.False(t, page.Page.HasMore)
			var got, policy []permissionrequest.ID
			var gotWho, policyWho []string
			for _, r := range res.Oldest {
				got, gotWho = append(got, r.ID()), append(gotWho, whose[r.ID()])
			}
			for _, it := range page.Page.Items {
				policy, policyWho = append(policy, it.Request.ID()), append(policyWho, whose[it.Request.ID()])
			}
			slices.Reverse(policy) // the queue is newest first, the summary oldest first
			slices.Reverse(policyWho)
			require.Equal(t, policyWho, gotWho, "the summary's rows are the policy's queue")
			require.Equal(t, policy, got)
			require.EqualValues(t, len(policy), res.Count, "the count is the policy's queue")
			require.Equal(t, c.want, gotWho)
			require.False(t, res.Capped)

			few, err := oldest.Handle(ctx, command.OldestDecidablePermissionRequestsQuery{TenantID: tid, Actor: c.a, Rows: 2})
			require.NoError(t, err)
			require.Equal(t, res.Count, few.Count, "the count does not depend on how many rows are shown")
			require.Len(t, few.Oldest, min(2, len(policy)))
			for i, r := range few.Oldest {
				require.Equal(t, got[i], r.ID(), "the oldest of the same set")
			}
			none, err := oldest.Handle(ctx, command.OldestDecidablePermissionRequestsQuery{TenantID: tid, Actor: c.a, Rows: 0})
			require.NoError(t, err)
			require.Equal(t, res.Count, none.Count, "counted even when no row is wanted")
			require.Empty(t, none.Oldest)
		})
	}
}
