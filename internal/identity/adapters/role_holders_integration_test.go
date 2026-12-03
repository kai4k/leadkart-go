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
	"encoding/json"
	"slices"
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
		_, _ = owner.Exec(done, `DELETE FROM identity.membership_permission_overrides WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`)
		_, _ = owner.Exec(done, `DELETE FROM identity.role_assignments WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`)
		_, _ = owner.Exec(done, `DELETE FROM identity.tenant_memberships WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`)
		_, _ = owner.Exec(done, `DELETE FROM identity.roles WHERE tenant_id IN (SELECT md5('rk' || g)::uuid FROM generate_series(0, 59) g)`)
		_, _ = owner.Exec(done, `ANALYZE identity.roles; ANALYZE identity.role_assignments; ANALYZE identity.tenant_memberships`)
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

	idKeys := uniqueKeysLeadingWithID(t, owner, "identity.tenant_memberships")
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
		others := slices.DeleteFunc(pgtest.IndexNames(out), func(name string) bool { return idKeys[name] })
		require.Equal(t, rankedHoldersIndexes, others, "%s plan reads other indexes:\n%s", mode, out)
		requireMemberIDProbes(t, out, idKeys, mode+" plan")
	}
}

// rankedHoldersIndexes are the indexes the ranked-holders read uses besides the candidates' own rows,
// exactly: the company's roles (idx_roles_tenant), the holding roles' assignments inside the company
// (idx_role_assignments_role and idx_role_assignments_tenant), the company's grants of the permissions
// (idx_perm_overrides_granted), each revoke probe (membership_permission_overrides_pkey), and for the
// rank the holder's assignments (role_assignments_pkey) and each of their roles (uq_roles_tenant_id).
// Each candidate's own row is one probe of a unique key on the membership id (requireMemberIDProbes).
var rankedHoldersIndexes = []string{
	"idx_perm_overrides_granted", "idx_role_assignments_role", "idx_role_assignments_tenant", "idx_roles_tenant",
	"membership_permission_overrides_pkey", "role_assignments_pkey", "uq_roles_tenant_id",
}

// uniqueKeysLeadingWithID reads from the catalogue the unique indexes of table whose first column is
// id: the keys a probe that fixes the id may use.
func uniqueKeysLeadingWithID(t *testing.T, conn *pgx.Conn, table string) map[string]bool {
	t.Helper()
	rows, err := conn.Query(t.Context(), `
		SELECT c.relname
		FROM   pg_index i
		JOIN   pg_class c ON c.oid = i.indexrelid
		JOIN   pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
		WHERE  i.indrelid = $1::regclass AND i.indisunique AND a.attname = 'id'`, table)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.NotEmpty(t, names)
	keys := make(map[string]bool, len(names))
	for _, name := range names {
		keys[name] = true
	}
	return keys
}

// requireMemberIDProbes requires every read of identity.tenant_memberships in an EXPLAIN (FORMAT JSON)
// plan to be an Index Scan of one of idKeys (uniqueKeysLeadingWithID) whose condition fixes the id, and
// at least one such read: a probe of the member's own row, whichever unique key on id serves it. The
// statements fix the id (and maybe the tenant too), which tenant_memberships_pkey and
// uq_memberships_id_tenant serve equally well; the planner's pick falls to the height of their B-trees,
// which the rows earlier tests wrote into the shared table decide, so a gate never pins it by name
// (APR-M7).
func requireMemberIDProbes(t *testing.T, plan string, idKeys map[string]bool, what string) {
	t.Helper()
	var plans []struct {
		Plan planNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal([]byte(plan), &plans))
	require.NotEmpty(t, plans)
	probes := 0
	plans[0].Plan.walk(func(n planNode) {
		if n.Relation != "tenant_memberships" {
			return
		}
		probes++
		require.Equal(t, "Index Scan", n.NodeType, "%s reads tenant_memberships other than by a key probe:\n%s", what, plan)
		require.True(t, idKeys[n.IndexName], "%s reads tenant_memberships through %q, not a unique key on id %v:\n%s", what, n.IndexName, idKeys, plan)
		require.Regexp(t, `\bid = `, n.IndexCond, "%s probes tenant_memberships without fixing the id:\n%s", what, plan)
	})
	require.Positive(t, probes, "%s never reads a member's own row:\n%s", what, plan)
}

// planNode is the part of an EXPLAIN (FORMAT JSON) node the gate reads.
type planNode struct {
	NodeType  string     `json:"Node Type"`
	Relation  string     `json:"Relation Name"`
	IndexName string     `json:"Index Name"`
	IndexCond string     `json:"Index Cond"`
	Plans     []planNode `json:"Plans"`
}

func (n planNode) walk(visit func(planNode)) {
	visit(n)
	for _, c := range n.Plans {
		c.walk(visit)
	}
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
