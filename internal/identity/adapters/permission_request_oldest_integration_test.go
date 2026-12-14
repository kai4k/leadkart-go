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
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Reviews FG-I1 and FA-I4: the Home reads the requests ONE decider may decide as one bounded read
// of the OLDEST pending requests, and answers their count and their oldest rows from that one set.
// The shipped statement walks the pending partial index from its oldest entry and stops at its
// window, whatever the queue length, probing each examined requester's live roles for their rank
// by primary key, under a custom and a generic plan, on a company with about 3,000 waiting requests
// among 20 others of 3,000 (every member holding a role; statistics gathered as the owner, as
// autovacuum does).
func TestListOldestPendingPermissionRequests_ReadsOneWindowThroughThePendingIndex(t *testing.T) {
	pool := repoFixture(t)
	ctx := t.Context()
	company := uuid.NewSHA1(uuid.NameSpaceOID, []byte("oldest-pending-company"))
	manager := uuid.NewSHA1(uuid.NameSpaceOID, []byte("oldest-pending-manager"))

	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// Each company's catalogue: the Company Owner (0), Administrator (10), Sales Manager (20),
	// Team Lead (30), Sales Executive (50) and a custom role (60). Role (t, k) is md5('opr'||t||'-'||k)
	// where t is 'c' for the company and 0..19 for the others.
	for _, sql := range []string{
		`SET session_replication_role = replica`,
		// the company: 3,300 requests, a tenth of them decided, one per member
		`INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
		   SELECT md5('opc' || g)::uuid, '` + company.String() + `', md5('opcm' || g)::uuid, 'crm.leads.read', 7, 'needed for the quarterly close',
		          CASE WHEN g % 10 = 0 THEN 'approved' ELSE 'pending' END, now() - (g || ' minutes')::interval, now()
		   FROM generate_series(1, 3300) g`,
		// twenty other companies of 3,000
		`INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
		   SELECT md5('opo' || g)::uuid, md5('opot' || (g % 20))::uuid, md5('opom' || g)::uuid, 'crm.leads.read', 7, 'needed for the quarterly close',
		          'pending', now() - (g || ' minutes')::interval, now()
		   FROM generate_series(1, 60000) g`,
		// the company's people: 3,000 members, 40 of them report to the manager
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at, reports_to)
		   SELECT md5('opcm' || g)::uuid, md5('opcp' || g)::uuid, '` + company.String() + `', 'active', now(),
		          CASE WHEN g <= 40 THEN '` + manager.String() + `'::uuid END
		   FROM generate_series(1, 3000) g`,
		// the roles of the company and of the twenty others, each carrying a permission array of the
		// size the seeded roles carry (a few dozen names), so the catalogue's pages are real ones
		`INSERT INTO identity.roles (id, tenant_id, name, is_system_default, is_super_admin, hierarchy_level, permissions, created_at, is_active)
		   SELECT md5('opr' || t || '-' || k)::uuid,
		          CASE WHEN t = 'c' THEN '` + company.String() + `'::uuid ELSE md5('opot' || t)::uuid END,
		          (ARRAY['Company Owner', 'Administrator', 'Sales Manager', 'Team Lead', 'Sales Executive', 'Field Trainee'])[k],
		          k = 1, false, (ARRAY[0, 10, 20, 30, 50, 60])[k],
		          (SELECT jsonb_agg(m || '.' || a) FROM unnest(ARRAY['crm.leads', 'crm.calls', 'crm.reminders', 'orders.orders', 'orders.payments',
		                  'orders.invoices', 'inventory.catalog', 'inventory.stock', 'dispatch.notes', 'tasks.work_items']) m,
		                  unnest(ARRAY['read', 'read_all', 'create', 'update']) a),
		          now(), true
		   FROM (SELECT 'c' AS t UNION ALL SELECT g::text FROM generate_series(0, 19) g) ts, generate_series(1, 6) k`,
		// every company member holds one role: one in a hundred is an Administrator (g % 100 = 1),
		// the rest Sales Executives; every requester of the others holds a Sales Executive role
		`INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
		   SELECT md5('opcm' || g)::uuid, md5('opr' || 'c' || '-' || CASE WHEN g % 100 = 1 THEN 2 ELSE 5 END)::uuid, '` + company.String() + `', now()
		   FROM generate_series(1, 3000) g`,
		`INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
		   SELECT md5('opom' || g)::uuid, md5('opr' || (g % 20) || '-' || 5)::uuid, md5('opot' || (g % 20))::uuid, now()
		   FROM generate_series(1, 60000) g`,
		`ANALYZE identity.permission_requests`,
		`ANALYZE identity.tenant_memberships`,
		`ANALYZE identity.roles`,
		`ANALYZE identity.role_assignments`,
	} {
		_, err = owner.Exec(ctx, sql)
		require.NoError(t, err)
	}
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row of
	// each table, copied from the company
	tail := pgtest.Tail{Seed: "opx", From: 1, To: 5000, Each: 1, Like: company.String()}
	// the rows, their pages, their B-tree heights and their statistics go back with the test
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "identity.role_assignments", Where: `membership_id IN (SELECT md5('opcm' || g)::uuid FROM generate_series(1, 3000) g)
			   OR membership_id IN (SELECT md5('opom' || g)::uuid FROM generate_series(1, 60000) g)`},
		pgtest.Rows{Table: "identity.roles", Where: `id IN (SELECT md5('opr' || t || '-' || k)::uuid
			   FROM (SELECT 'c' AS t UNION ALL SELECT g::text FROM generate_series(0, 19) g) ts, generate_series(1, 6) k)`},
		pgtest.Rows{Table: "identity.permission_requests", Where: `id IN (SELECT md5('opc' || g)::uuid FROM generate_series(1, 3300) g)
			   OR id IN (SELECT md5('opo' || g)::uuid FROM generate_series(1, 60000) g)`},
		pgtest.Rows{Table: "identity.tenant_memberships", Where: `id IN (SELECT md5('opcm' || g)::uuid FROM generate_series(1, 3000) g)`},
		tail.Rows("identity.permission_requests"), tail.Rows("identity.tenant_memberships"), tail.Rows("identity.roles"), tail.Rows("identity.role_assignments"))
	pgtest.SeedTail(t, owner, tail, "identity.permission_requests", "identity.tenant_memberships", "identity.roles", "identity.role_assignments")

	tid := tenant.ID(company.String())
	reqs := adapters.NewPermissionRequestRepository(pool, pg.NewTransactor(pool))
	read := func(t *testing.T, f permissionrequest.PendingFilter, rows, window int) permissionrequest.OldestPending {
		t.Helper()
		got, err := reqs.ListOldestPending(ctx, tid, f, rows, window)
		require.NoError(t, err)
		return got
	}
	admin := permissionrequest.PendingFilter{RankBound: true, RankFloor: 10}
	t.Run("one set: the window count and its oldest rows, whole company and one manager's reports", func(t *testing.T) { // arch-test:serial — reads the rows this test seeded
		whole := read(t, admin, 5, 101)
		require.Equal(t, 101, whole.Waiting, "counted up to the window, however many wait")
		require.Len(t, whole.Requests, 5, "only the rows the widget shows")
		for i := 1; i < len(whole.Requests); i++ {
			require.False(t, whole.Requests[i].CreatedAt().Before(whole.Requests[i-1].CreatedAt()), "oldest first")
		}
		all := read(t, admin, 5000, 5000)
		require.Len(t, all.Requests, all.Waiting, "the rows are the counted set")
		require.Equal(t, all.Requests[:5], whole.Requests, "the oldest of the same set")
		none := read(t, admin, 0, 101)
		require.Equal(t, 101, none.Waiting, "counted even when no row is wanted")
		require.Empty(t, none.Requests)

		mine := read(t, permissionrequest.PendingFilter{ReportsTo: membership.ID(manager.String()), RankBound: true, RankFloor: 20}, 5000, 101)
		require.LessOrEqual(t, mine.Waiting, 40, "only the manager's reports")
		require.NotZero(t, mine.Waiting)
		require.Len(t, mine.Requests, mine.Waiting)
	})

	t.Run("never the caller's own request, never a member the caller does not outrank", func(t *testing.T) { // arch-test:serial — reads the rows this test seeded
		var one uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('opcm' || 2)::uuid`).Scan(&one))
		unbound := read(t, permissionrequest.PendingFilter{}, 0, 5000).Waiting
		mineOut := read(t, permissionrequest.PendingFilter{Excluding: membership.ID(one.String())}, 0, 5000).Waiting
		require.Equal(t, unbound-1, mineOut, "the caller's own request is not counted")
		// thirty members hold the Administrator role (g % 100 = 1, each with one pending request):
		// an actor of rank 9 outranks them, an Administrator (10) does not
		below := read(t, permissionrequest.PendingFilter{RankBound: true, RankFloor: 9}, 0, 5000).Waiting
		atAdmin := read(t, admin, 0, 5000).Waiting
		require.Equal(t, unbound, below, "a rank-9 actor outranks every requester here")
		require.Equal(t, below-30, atAdmin, "an Administrator decides no request of an Administrator")
		require.Zero(t, read(t, permissionrequest.PendingFilter{RankBound: true, RankFloor: 99}, 0, 5000).Waiting, "rank 99 outranks nobody")
	})

	st := pgtest.ShippedStatement(t, "sql/permission_requests.sql", "ListOldestDecidablePermissionRequestsInTenant")
	for name, named := range map[string]map[string]any{
		"an administrator, whole company":      {"tenant_id": company, "excluding": uuid.New(), "rank_floor": int32(10), "window_size": int32(101), "row_limit": int32(5)},
		"a manager, their reports":             {"tenant_id": company, "excluding": manager, "reports_to": manager, "rank_floor": int32(20), "window_size": int32(101), "row_limit": int32(5)},
		"an exempt operator, rank not binding": {"tenant_id": company, "window_size": int32(101), "row_limit": int32(5)},
	} {
		args := st.Args(t, nil, named)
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
			// Exactly the statement's own indexes: the pending index, the reports-to walk
			// (idx_memberships_reports_to, planned as an InitPlan even when its parameter is NULL), and,
			// wherever the rank may bind, one key probe per examined requester: their assignments by
			// role_assignments_pkey (membership_id first) and each role by its (tenant_id, id) key.
			// A custom plan for an exempt caller (rank NULL) drops the probe; nothing else, never a
			// table scan.
			want := []string{"idx_memberships_reports_to", "idx_permission_requests_tenant_pending", "role_assignments_pkey", "uq_roles_tenant_id"}
			if _, bound := named["rank_floor"]; !bound && mode == "custom" {
				want = want[:2]
			}
			require.Equal(t, want, pgtest.IndexNames(got), "%s / %s plan reads other indexes than its own:\n%s", name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s / %s plan scans a table:\n%s", name, mode, got)
			// The window: a Limit whose one direct input (InitPlans and SubPlans aside) is the pending
			// index read backwards (oldest first), never a sort of the queue. The outer Limit keeps the
			// shown rows of it.
			var explained []map[string]any
			require.NoError(t, json.Unmarshal([]byte(got), &explained))
			top, _ := explained[0]["Plan"].(map[string]any)
			require.Equal(t, "Limit", top["Node Type"], "%s / %s plan is not bounded by its limit:\n%s", name, mode, got)
			require.True(t, windowOverPendingIndex(top), "%s / %s plan does not cut the queue's index at its window:\n%s", name, mode, got)
		}
	}
}

// windowOverPendingIndex: somewhere under the EXPLAIN (FORMAT JSON) node n, a Limit whose only
// direct input (InitPlans and SubPlans aside) is idx_permission_requests_tenant_pending read
// backwards (the index is created_at DESC, so backwards is oldest first).
func windowOverPendingIndex(n map[string]any) bool {
	children, _ := n["Plans"].([]any)
	if n["Node Type"] == "Limit" {
		var inputs []string
		for _, c := range children {
			child, _ := c.(map[string]any)
			if rel := child["Parent Relationship"]; rel != "InitPlan" && rel != "SubPlan" {
				inputs = append(inputs, fmt.Sprint(child["Node Type"], " ", child["Scan Direction"], " ", child["Index Name"]))
			}
		}
		if len(inputs) == 1 && inputs[0] == "Index Scan Backward idx_permission_requests_tenant_pending" {
			return true
		}
	}
	for _, c := range children {
		if child, ok := c.(map[string]any); ok && windowOverPendingIndex(child) {
			return true
		}
	}
	return false
}
