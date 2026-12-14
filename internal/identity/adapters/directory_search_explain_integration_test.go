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

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// C3-2: the directory search is bounded by the company's own members: under a custom and a generic plan the
// statement walks the tenant's index and probes the person by primary key, never every company's members and
// never a scan of the persons table. (A trigram or lower() index cannot serve it behind row-level security:
// those operators are not leakproof, so the search stays a filter over the company's members.)
func TestDirectorySearch_StaysInsideTheCompanyUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// The rows land in the package's shared tables, whose pages, B-tree heights and statistics every later
	// plan gate reads: they go back with the test.
	companies := "tenant_id IN (SELECT md5('dt' || g)::uuid FROM generate_series(0, 5) g)"
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one member
	tail := pgtest.Tail{Seed: "dt", From: 6, To: 5005, Each: 1, Like: pgtest.Company("dt", 0)}
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "identity.role_assignments", Where: companies}, tail.Rows("identity.role_assignments"),
		pgtest.Rows{Table: "identity.tenant_memberships", Where: companies}, tail.Rows("identity.tenant_memberships"),
		pgtest.Rows{Table: "identity.persons", Where: "id IN (SELECT md5('dp' || g)::uuid FROM generate_series(1, 300000) g)"})
	// 6 companies x 600 members, among 300,000 people of the platform (a person is global: most have no
	// membership here, which is what makes a scan of the persons table the thing to rule out)
	_, err = owner.Exec(ctx, `INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
		SELECT md5('dp' || g)::uuid, 'member' || g || '@example.test', 'First' || g, 'Last' || g, now()
		FROM generate_series(1, 300000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		SELECT md5('dm' || g)::uuid, md5('dp' || g)::uuid, md5('dt' || (g % 6))::uuid, 'active', now() - (g || ' minutes')::interval
		FROM generate_series(1, 3600) g`)
	require.NoError(t, err)
	// every member holds one of the company's eight roles: the role filter's EXISTS probes the member's
	// assignments, and the statistics of that table are this test's own, not an earlier test's (an
	// assignments table last analysed empty makes a scan of it the cheapest plan)
	_, err = owner.Exec(ctx, `INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
		SELECT md5('dm' || g)::uuid, md5('dr' || (g % 6) || '-' || (g % 8))::uuid, md5('dt' || (g % 6))::uuid, now()
		FROM generate_series(1, 3600) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE identity.persons`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "identity.tenant_memberships", "identity.role_assignments") // and analysed
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('dt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/memberships.sql", "ListMembershipsFilteredPage")
	args := st.Args(t, nil, map[string]any{
		"tenant_id": tenantID, "status_filter": "active", "manager_filter": "", "search_pattern": "%last42%",
		"before_joined_at": pagination.FirstPageSortValue(), "before_id": uuid.Max, "limit": 51,
	})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.NotContains(t, got, "Seq Scan", "%s plan scans a whole table:\n%s", mode, got)
		require.Contains(t, got, "idx_memberships_tenant", "%s plan does not start from the company's own members:\n%s", mode, got)
	}
}
