//go:build integration

// arch-test:no-timeout-needed — uses the shared pgtest container (per-package); package-level
//   `task ci:test:int -timeout=15m` bounds execution.
//
// arch-test:raw-sql-justified — the plan gate bulk-seeds a realistic queue (thousands of rows) as the
//   schema owner, set-based, and gathers its statistics as the owner does.
// arch-test:serial — the subtest reads the rows the test seeded.
//
// Serial on purpose: the plan gate seeds a realistic queue and runs ANALYZE as the owner; rows are
// isolated by row-level security, the planner statistics are not.

package adapters_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Review FG-I1: the Home reads the approver queue as one bounded window of the OLDEST pending
// requests. The shipped statement walks the pending partial index backwards and stops at its limit,
// whatever the queue length, under a custom and a generic plan, on a company with about 3,000 waiting
// requests among 20 others of 200 (statistics gathered as the owner, as autovacuum does).
func TestListOldestPendingPermissionRequests_ReadsOneWindowThroughThePendingIndex(t *testing.T) {
	pool := repoFixture(t)
	ctx := t.Context()
	company := uuid.NewSHA1(uuid.NameSpaceOID, []byte("oldest-pending-company"))
	manager := uuid.NewSHA1(uuid.NameSpaceOID, []byte("oldest-pending-manager"))

	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for _, sql := range []string{
		`SET session_replication_role = replica`,
		// the company: 3,300 requests, a tenth of them decided, one per member
		`INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
		   SELECT md5('opc' || g)::uuid, '` + company.String() + `', md5('opcm' || g)::uuid, 'crm.leads.read', 7, 'needed for the quarterly close',
		          CASE WHEN g % 10 = 0 THEN 'approved' ELSE 'pending' END, now() - (g || ' minutes')::interval, now()
		   FROM generate_series(1, 3300) g`,
		// twenty other companies of 200
		`INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
		   SELECT md5('opo' || g)::uuid, md5('opot' || (g % 20))::uuid, md5('opom' || g)::uuid, 'crm.leads.read', 7, 'needed for the quarterly close',
		          'pending', now() - (g || ' minutes')::interval, now()
		   FROM generate_series(1, 60000) g`,
		// the company's people: 3,000 members, 40 of them report to the manager
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at, reports_to)
		   SELECT md5('opcm' || g)::uuid, md5('opcp' || g)::uuid, '` + company.String() + `', 'active', now(),
		          CASE WHEN g <= 40 THEN '` + manager.String() + `'::uuid END
		   FROM generate_series(1, 3000) g`,
		`ANALYZE identity.permission_requests`,
		`ANALYZE identity.tenant_memberships`,
	} {
		_, err = owner.Exec(ctx, sql)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		for _, sql := range []string{
			`DELETE FROM identity.permission_requests WHERE id IN (SELECT md5('opc' || g)::uuid FROM generate_series(1, 3300) g)
			   OR id IN (SELECT md5('opo' || g)::uuid FROM generate_series(1, 60000) g)`,
			`DELETE FROM identity.tenant_memberships WHERE id IN (SELECT md5('opcm' || g)::uuid FROM generate_series(1, 3000) g)`,
			`ANALYZE identity.permission_requests`, `ANALYZE identity.tenant_memberships`,
		} {
			_, _ = owner.Exec(done, sql)
		}
	})

	t.Run("the repository answers the oldest window, whole company and one manager's reports", func(t *testing.T) { // arch-test:serial — reads the rows this test seeded
		reqs := adapters.NewPermissionRequestRepository(pool, pg.NewTransactor(pool))
		whole, err := reqs.ListOldestPending(ctx, tenant.ID(company.String()), "", 101)
		require.NoError(t, err)
		require.Len(t, whole, 101, "a window and one more row, to know that more wait")
		for i := 1; i < len(whole); i++ {
			require.False(t, whole[i].CreatedAt().Before(whole[i-1].CreatedAt()), "oldest first")
		}
		mine, err := reqs.ListOldestPending(ctx, tenant.ID(company.String()), membership.ID(manager.String()), 101)
		require.NoError(t, err)
		require.LessOrEqual(t, len(mine), 40, "only the manager's reports")
		require.NotEmpty(t, mine)
	})

	t.Run("the count is capped and leaves the caller's own requests out", func(t *testing.T) { // arch-test:serial — reads the rows this test seeded
		reqs := adapters.NewPermissionRequestRepository(pool, pg.NewTransactor(pool))
		n, err := reqs.CountPending(ctx, tenant.ID(company.String()), "", "", 101)
		require.NoError(t, err)
		require.Equal(t, 101, n, "capped one past the window, however many wait")
		few, err := reqs.CountPending(ctx, tenant.ID(company.String()), membership.ID(manager.String()), "", 101)
		require.NoError(t, err)
		require.LessOrEqual(t, few, 40)
		// the seeded requester md5('opcm'||1) is one member's only request: excluding him takes it away
		var one uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('opcm' || 1)::uuid`).Scan(&one))
		all, err := reqs.CountPending(ctx, tenant.ID(company.String()), "", membership.ID(one.String()), 5000)
		require.NoError(t, err)
		allIn, err := reqs.CountPending(ctx, tenant.ID(company.String()), "", "", 5000)
		require.NoError(t, err)
		require.Equal(t, allIn-1, all, "the caller's own request is not counted")
	})
	count := pgtest.ShippedStatement(t, "sql/permission_requests.sql", "CountPendingPermissionRequestsInTenantCapped")
	for name, mgr := range map[string]any{"whole company": nil, "a manager's reports": manager} {
		args := count.Args([]any{company, int32(101), mgr, uuid.New()}, nil)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return count.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return count.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := pool.Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, company.String())
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			// An aggregate over a LIMITed subquery reading the pending index (a manager's reports-to walk
			// may stand beside it): at most 101 entries, never a scan of the table.
			idx := pgtest.IndexNames(got)
			require.Contains(t, idx, "idx_permission_requests_tenant_pending", "count %s / %s does not read the pending index:\n%s", name, mode, got)
			require.Subset(t, []string{"idx_memberships_reports_to", "idx_permission_requests_tenant_pending"}, idx, "count %s / %s reads another index:\n%s", name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "count %s / %s scans a table:\n%s", name, mode, got)
			require.Contains(t, got, `"Node Type": "Limit"`, "count %s / %s is not bounded by a limit:\n%s", name, mode, got)
		}
	}

	st := pgtest.ShippedStatement(t, "sql/permission_requests.sql", "ListOldestPendingPermissionRequestsInTenant")
	for name, mgr := range map[string]any{"whole company": nil, "a manager's reports": manager} {
		args := st.Args([]any{company, int32(101), mgr}, nil)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := pool.Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, company.String())
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			// The statement's own index, read in order and stopped at the limit: no sort of the queue,
			// no sequential scan. The reports-to walk of a manager (idx_memberships_reports_to) may
			// stand beside it, never another index of the table.
			idx := pgtest.IndexNames(got)
			require.Contains(t, idx, "idx_permission_requests_tenant_pending", "%s / %s plan does not read the pending index:\n%s", name, mode, got)
			require.Subset(t, []string{"idx_memberships_reports_to", "idx_permission_requests_tenant_pending"}, idx, "%s / %s plan reads another index:\n%s", name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s / %s plan scans a table:\n%s", name, mode, got)
			// The queue itself is the LIMIT's one direct input: the pending index read backwards (oldest
			// first), never a sort of the queue. (A manager's reports-to walk sits in an InitPlan; its own
			// sort of a few rows is not the queue's.)
			var explained []struct {
				Plan struct {
					NodeType string `json:"Node Type"`
					Plans    []struct {
						NodeType  string `json:"Node Type"`
						Relation  string `json:"Parent Relationship"`
						Direction string `json:"Scan Direction"`
						Index     string `json:"Index Name"`
					} `json:"Plans"`
				} `json:"Plan"`
			}
			require.NoError(t, json.Unmarshal([]byte(got), &explained))
			require.Equal(t, "Limit", explained[0].Plan.NodeType, "%s / %s plan is not bounded by its limit:\n%s", name, mode, got)
			var inputs []string
			for _, p := range explained[0].Plan.Plans {
				if p.Relation == "InitPlan" {
					continue
				}
				inputs = append(inputs, p.NodeType+" "+p.Direction+" "+p.Index)
			}
			require.Equal(t, []string{"Index Scan Backward idx_permission_requests_tenant_pending"}, inputs, "%s / %s plan does not walk the queue's index backwards under its limit:\n%s", name, mode, got)
		}
	}
}
