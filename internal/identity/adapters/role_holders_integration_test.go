//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:serial — seeds rows shared by every subtest.
// arch-test:raw-sql-justified — seeds tens of thousands of rows in a few statements as the schema owner and
// reads the plans of the SHIPPED statement text (read out of the sqlc file); the repositories insert one
// aggregate at a time.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The approvals notification's read of who may decide (design 2026-11-29): the active holders of a
// permission (or of tenant.admin) through a role, each with their rank, in one read that starts
// from the company's own roles and assignments by index under a custom and a generic plan, with
// realistic statistics (60 companies, 600 members each, eight roles each, one in seven gone).
func TestPermissionHolders_RankedHoldersAreOneIndexedRead(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		if err := pgtest.Purge(done, owner,
			`DELETE FROM identity.membership_permission_overrides WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`,
			`DELETE FROM identity.role_assignments WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`,
			`DELETE FROM identity.tenant_memberships WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`,
			`DELETE FROM identity.roles WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`); err != nil {
			t.Error(err)
		}
		if err := pgtest.Settle(done, owner, "identity.roles", "identity.role_assignments", "identity.tenant_memberships", "identity.membership_permission_overrides"); err != nil {
			t.Error(err)
		}
	})
	// role 0 approves discounts at the team-lead level, role 1 is an administrator (tenant.admin), the rest neither
	_, err = owner.Exec(ctx, `INSERT INTO identity.roles (id, tenant_id, name, hierarchy_level, permissions, created_at)
		SELECT md5('rkr' || t || '-' || r)::uuid, md5('rk' || t)::uuid, 'Role ' || r,
		       CASE r WHEN 0 THEN 30 WHEN 1 THEN 10 ELSE 50 END,
		       CASE r WHEN 0 THEN '["orders.discounts.approve"]'::jsonb WHEN 1 THEN '["tenant.admin"]'::jsonb ELSE '["orders.quotations.read"]'::jsonb END,
		       now()
		FROM generate_series(0, 59) t, generate_series(0, 7) r`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		SELECT md5('rkm' || g)::uuid, md5('rkp' || g)::uuid, md5('rk' || (g % 60))::uuid,
		       CASE WHEN g % 7 = 0 THEN 'inactive' ELSE 'active' END, now()
		FROM generate_series(1, 36000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
		SELECT md5('rkm' || g)::uuid, md5('rkr' || (g % 60) || '-' || ((g / 60) % 8))::uuid, md5('rk' || (g % 60))::uuid, now()
		FROM generate_series(1, 36000) g`)
	require.NoError(t, err)
	// Per-member overrides, as the token reads them: one member in thirteen carries an unrelated
	// grant (realistic statistics); in company 0, g=120 (a role without the permission) is granted it
	// until tomorrow, g=180 (likewise) holds a grant that expired yesterday, g=480 (a discount
	// approver by role) has it revoked, and g=60 (an administrator) has it revoked too but still
	// holds tenant.admin, which implies it.
	_, err = owner.Exec(ctx, `INSERT INTO identity.membership_permission_overrides (membership_id, permission_name, kind, tenant_id, updated_at, expires_at)
		SELECT md5('rkm' || g)::uuid, 'orders.quotations.manage', 'granted', md5('rk' || (g % 60))::uuid, now(), NULL
		FROM generate_series(1, 36000) g WHERE g % 13 = 0 AND g NOT IN (60, 120, 180, 480)
		UNION ALL SELECT md5('rkm120')::uuid, 'orders.discounts.approve', 'granted', md5('rk0')::uuid, now(), now() + interval '1 day'
		UNION ALL SELECT md5('rkm180')::uuid, 'orders.discounts.approve', 'granted', md5('rk0')::uuid, now(), now() - interval '1 day'
		UNION ALL SELECT md5('rkm480')::uuid, 'orders.discounts.approve', 'revoked', md5('rk0')::uuid, now(), NULL
		UNION ALL SELECT md5('rkm60')::uuid, 'orders.discounts.approve', 'revoked', md5('rk0')::uuid, now(), NULL`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.roles; ANALYZE identity.role_assignments; ANALYZE identity.tenant_memberships; ANALYZE identity.membership_permission_overrides`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rk0')::uuid`).Scan(&tenantID))
	member := func(g int) membership.ID {
		var id uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rkm' || $1::int)::uuid`, g).Scan(&id))
		return membership.ID(id.String())
	}

	got, err := adapters.NewPermissionHolderReader(sharedPG.Pool(), pg.NewTransactor(sharedPG.Pool())).
		ActiveHoldersWithRank(ctx, tenant.ID(tenantID.String()), []string{"orders.discounts.approve", "tenant.admin"})
	require.NoError(t, err)
	ranks := map[int]int{}
	held := map[membership.ID]int{}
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

	st := pgtest.ShippedStatement(t, "sql/permission_holders.sql", "ListActiveHoldersWithRank")
	args := st.Args(nil, map[string]any{"tenant_id": tenantID, "permissions": []string{"orders.discounts.approve", "tenant.admin"}, "now": time.Now().UTC()})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		out, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, out, "Seq Scan", "%s plan scans a whole table:\n%s", mode, out)
		require.Equal(t, rankedHoldersIndexes, pgtest.IndexNamesTied(out, membershipProbeIndexes), "%s plan reads other indexes:\n%s", mode, out)
	}
}

// rankedHoldersIndexes are the indexes the ranked-holders read uses, exactly: the company's roles
// (idx_roles_tenant), the holding roles' assignments inside the company (idx_role_assignments_role
// and idx_role_assignments_tenant), the company's grants of the permissions (idx_perm_overrides_granted),
// each revoke probe (membership_permission_overrides_pkey), each candidate's own row
// (uq_memberships_id_tenant), and for the rank the holder's assignments (role_assignments_pkey) and
// each of their roles (uq_roles_tenant_id).
// membershipProbeIndexes are the two unique indexes that serve a membership's one-row probe by id
// (the primary key and uq_memberships_id_tenant): equal in cost, so the planner's pick between
// them is not asserted (re-review 5 M5); the group is reported as its first name.
var membershipProbeIndexes = []string{"uq_memberships_id_tenant", "tenant_memberships_pkey"}

var rankedHoldersIndexes = []string{
	"idx_perm_overrides_granted", "idx_role_assignments_role", "idx_role_assignments_tenant", "idx_roles_tenant",
	"membership_permission_overrides_pkey", "role_assignments_pkey", "uq_memberships_id_tenant", "uq_roles_tenant_id",
}

// C4-1: the holder count is one grouped read inside the company: it counts active members only, and
// walks the company's own assignments by index under a custom and a generic plan.
func TestRoleHolders_CountActiveMembersPerRoleByIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// The rows land in the package's shared tables, whose statistics every later plan gate reads: they go
	// away with the test.
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		if err := pgtest.Purge(done, owner,
			`DELETE FROM identity.role_assignments WHERE tenant_id IN (SELECT md5('ht' || g)::uuid FROM generate_series(0, 59) g)`,
			`DELETE FROM identity.tenant_memberships WHERE tenant_id IN (SELECT md5('ht' || g)::uuid FROM generate_series(0, 59) g)`); err != nil {
			t.Error(err)
		}
		if err := pgtest.Settle(done, owner, "identity.role_assignments", "identity.tenant_memberships"); err != nil {
			t.Error(err)
		}
	})
	// 60 companies x 600 members, two roles each; every 7th member has left
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		SELECT md5('hm' || g)::uuid, md5('hp' || g)::uuid, md5('ht' || (g % 60))::uuid,
		       CASE WHEN g % 7 = 0 THEN 'inactive' ELSE 'active' END, now()
		FROM generate_series(1, 36000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
		SELECT md5('hm' || g)::uuid, md5('hr' || (g % 60) || '-' || r)::uuid, md5('ht' || (g % 60))::uuid, now()
		FROM generate_series(1, 36000) g, generate_series(1, 2) r`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.tenant_memberships; ANALYZE identity.role_assignments`)
	require.NoError(t, err)
	var tenantID, roleID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ht0')::uuid, md5('hr0-1')::uuid`).Scan(&tenantID, &roleID))

	got, err := adapters.NewRoleHoldersPG(sharedPG.Pool(), pg.NewTransactor(sharedPG.Pool())).
		CountActiveHolders(ctx, tenant.ID(tenantID.String()))
	require.NoError(t, err)
	// company 0 holds members g = 60, 120, ... 36000 (600 of them); the 85 whose g is a multiple of 7 left
	require.Equal(t, 515, got[role.ID(roleID.String())])
	require.Len(t, got, 2, "only this company's roles are counted")

	st := pgtest.ShippedStatement(t, "sql/roles.sql", "CountActiveHoldersByRole")
	args := st.Args(nil, map[string]any{"tenant_id": tenantID})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		out, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, out, "Seq Scan", "%s plan scans a whole table:\n%s", mode, out)
		require.Contains(t, out, "idx_role_assignments_tenant", "%s plan does not start from the company's assignments:\n%s", mode, out)
	}

	// RG2-M12: one role's holders, counted from that role's own assignments.
	one, err := adapters.NewRoleHoldersPG(sharedPG.Pool(), pg.NewTransactor(sharedPG.Pool())).
		CountActiveHoldersOf(ctx, tenant.ID(tenantID.String()), role.ID(roleID.String()))
	require.NoError(t, err)
	require.Equal(t, 515, one, "the one-role count agrees with the grouped one")
	single := pgtest.ShippedStatement(t, "sql/roles.sql", "CountActiveHoldersOfRole")
	singleArgs := single.Args(nil, map[string]any{"tenant_id": tenantID, "role_id": roleID})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return single.Plan(ctx, tx, singleArgs...) },
		"generic": func(tx pgx.Tx) (string, error) { return single.GenericPlan(ctx, tx, singleArgs...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		out, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, out, "Seq Scan", "%s one-role plan scans a whole table:\n%s", mode, out)
		require.Contains(t, out, "idx_role_assignments_role", "%s one-role plan does not start from the role's assignments:\n%s", mode, out)
	}
}
