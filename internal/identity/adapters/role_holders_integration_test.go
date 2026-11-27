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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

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
		_, _ = owner.Exec(done, `DELETE FROM identity.role_assignments WHERE tenant_id IN (SELECT md5('ht' || g)::uuid FROM generate_series(0, 59) g)`)
		_, _ = owner.Exec(done, `DELETE FROM identity.tenant_memberships WHERE tenant_id IN (SELECT md5('ht' || g)::uuid FROM generate_series(0, 59) g)`)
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
