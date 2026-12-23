//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:serial — seeds rows shared by every subtest.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// The approvals notification's read of who may decide (design 2026-11-29): the active holders of a
// permission (or of tenant.admin) through a role, each with their rank, in one read that starts
// from the company's own roles and assignments by index under a custom and a generic plan, with
// realistic statistics (60 companies, 600 members each, eight roles each, one in seven gone).
func TestPermissionHolders_RankedHoldersAreOneIndexedRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := replicaOwner(t)
	// role 0 approves discounts at the team-lead level, role 1 is an administrator (tenant.admin), the rest neither
	seedtest.HolderGate(ctx, t, owner)
	pgtest.Analyze(t, owner, "identity.roles", "identity.role_assignments", "identity.tenant_memberships", "identity.membership_permission_overrides")
	tenantID := uuid.MustParse(pgtest.Company("rk", 0))
	member := func(g int) memberid.ID { return memberid.ID(pgtest.Company("rkm", g)) }

	got, err := adapters.NewPermissionHolderReader(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t))).
		ActiveHoldersWithRank(ctx, tenancy.ID(tenantID.String()), []string{"orders.discounts.approve", "tenant.admin"})
	require.NoError(t, err)
	ranks := map[int]int{}
	held := map[memberid.ID]int{}
	for _, h := range got {
		ranks[h.Rank]++
		held[h.ID] = h.Rank
	}
	// company 0 holds g = 60, 120, ...: role (g/60)%8 is 0 or 1 for a quarter of them, less the leavers
	require.NotEmpty(t, got)
	require.Equal(t, len(got), ranks[30]+ranks[10]+ranks[50], "the discount approvers (rank 30), the administrators (rank 10) and one grant (rank 50): %v", ranks)
	require.Positive(t, ranks[30])
	require.Positive(t, ranks[10])
	require.Equal(t, 1, ranks[50], "only the member granted the permission holds it outside the roles")
	require.Equal(t, 50, held[member(120)], "a grant-only approver holds it")
	require.NotContains(t, held, member(180), "an expired grant holds nothing")
	require.NotContains(t, held, member(480), "a role holder whose permission is revoked does not hold it")
	require.Equal(t, 10, held[member(60)], "an administrator holds it through tenant.admin, whatever the revoke of the permission itself")
	require.Equal(t, 30, held[member(960)], "a plain role holder holds it")

	memberKeys := pgtest.UniqueKeysWith(t, sharedPG.Pool(t), "identity.tenant_memberships", "id")
	roleKeys := pgtest.UniqueKeysWith(t, sharedPG.Pool(t), "identity.roles", "id")
	st := pgtest.ShippedStatement(t, "sql/permission_holders.sql", "ListActiveHoldersWithRank")
	args := st.Args(t, nil, map[string]any{"tenant_id": tenantID, "permissions": []string{"orders.discounts.approve", "tenant.admin"}, "now": time.Now().UTC()})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
		out, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, out, "Seq Scan", "%s plan scans a whole table:\n%s", mode, out)
		others := slices.DeleteFunc(pgtest.IndexNames(out), func(name string) bool {
			_, member := memberKeys.Indexes[name]
			_, role := roleKeys.Indexes[name]
			return member || role
		})
		require.Equal(t, rankedHoldersIndexes, others, "%s plan reads other indexes:\n%s", mode, out)
		memberKeys.RequireProbes(t, out, mode+" plan")
		roleKeys.RequireKeyReadsToProbe(t, out, mode+" plan's rank")
	}
}

// rankedHoldersIndexes are the indexes the ranked-holders read uses besides the unique-key probes,
// exactly: the company's roles (idx_roles_tenant), the holding roles' assignments inside the company
// (idx_role_assignments_role and idx_role_assignments_tenant), the company's grants of the permissions
// (idx_perm_overrides_granted), each revoke probe (membership_permission_overrides_pkey), and for the
// rank the holder's assignments (role_assignments_pkey).
//
// Two reads are unique-key probes, judged by property and never pinned by name (APR-M7): each
// candidate's own row (every read of tenant_memberships, by its id) and, for the rank, each of the
// holder's roles (by its id, with the tenant). tenant_memberships_pkey (id) and uq_memberships_id_tenant
// (id, tenant_id) serve the first equally well, roles_pkey (id) and uq_roles_tenant_id (tenant_id, id)
// the second; the planner breaks each tie on the height of the two B-trees, which the rows of other
// tests decide.
var rankedHoldersIndexes = []string{
	"idx_perm_overrides_granted", "idx_role_assignments_role", "idx_role_assignments_tenant", "idx_roles_tenant",
	"membership_permission_overrides_pkey", "role_assignments_pkey",
}

// C4-1: the holder count is one grouped read inside the company: it counts active members only, and
// walks the company's own assignments by index under a custom and a generic plan.
func TestRoleHolders_CountActiveMembersPerRoleByIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := replicaOwner(t)
	// 60 companies x 600 members, two roles each; every 7th member has left
	seedtest.HolderCountGate(ctx, t, owner)
	pgtest.Analyze(t, owner, "identity.tenant_memberships", "identity.role_assignments")
	tenantID, roleID := uuid.MustParse(pgtest.Company("ht", 0)), uuid.MustParse(pgtest.Company("hr0-", 1))

	got, err := adapters.NewRoleHoldersPG(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t))).
		CountActiveHolders(ctx, tenancy.ID(tenantID.String()))
	require.NoError(t, err)
	// company 0 holds members g = 60, 120, ... 36000 (600 of them); the 85 whose g is a multiple of 7 left
	require.Equal(t, 515, got[role.ID(roleID.String())])
	require.Len(t, got, 2, "only this company's roles are counted")

	st := pgtest.ShippedStatement(t, "sql/roles.sql", "CountActiveHoldersByRole")
	args := st.Args(t, nil, map[string]any{"tenant_id": tenantID})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
		out, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, out, "Seq Scan", "%s plan scans a whole table:\n%s", mode, out)
		require.Contains(t, out, "idx_role_assignments_tenant", "%s plan does not start from the company's assignments:\n%s", mode, out)
	}

	// RG2-M12: one role's holders, counted from that role's own assignments.
	one, err := adapters.NewRoleHoldersPG(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t))).
		CountActiveHoldersOf(ctx, tenancy.ID(tenantID.String()), role.ID(roleID.String()))
	require.NoError(t, err)
	require.Equal(t, 515, one, "the one-role count agrees with the grouped one")
	single := pgtest.ShippedStatement(t, "sql/roles.sql", "CountActiveHoldersOfRole")
	singleArgs := single.Args(t, nil, map[string]any{"tenant_id": tenantID, "role_id": roleID})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return single.Plan(ctx, tx, singleArgs...) },
		"generic": func(tx pgx.Tx) (string, error) { return single.GenericPlan(ctx, tx, singleArgs...) },
	} {
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
		out, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, out, "Seq Scan", "%s one-role plan scans a whole table:\n%s", mode, out)
		require.Contains(t, out, "idx_role_assignments_role", "%s one-role plan does not start from the role's assignments:\n%s", mode, out)
	}
}
