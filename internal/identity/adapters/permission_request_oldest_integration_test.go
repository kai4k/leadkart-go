//go:build integration

// arch-test:no-timeout-needed — uses the per-test clone database; package-level
//   `task ci:test:int -timeout=15m` bounds execution.
// arch-test:serial — the subtest reads the rows the test seeded.
//
// Serial on purpose: the plan gate seeds a realistic queue and runs ANALYZE as the owner; rows are
// isolated by row-level security, the planner statistics are not.

package adapters_test

import (
	"encoding/json"
	"fmt"
	"testing"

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
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

// Reviews FG-I1 and FA-I4: the Home reads the requests ONE decider may decide as one bounded read
// of the OLDEST pending requests, and answers their count and their oldest rows from that one set.
// The shipped statement walks the pending partial index from its oldest entry and stops at its
// window, whatever the queue length, probing each examined requester's live roles for their rank
// by primary key, under a custom and a generic plan, on a company with about 3,000 waiting requests
// among 20 others of 3,000 (every member holding a role; statistics gathered as the owner, as
// autovacuum does).
func TestListOldestPendingPermissionRequests_ReadsOneWindowThroughThePendingIndex(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	ctx := t.Context()
	company := uuid.NewSHA1(uuid.NameSpaceOID, []byte("oldest-pending-company"))
	manager := uuid.NewSHA1(uuid.NameSpaceOID, []byte("oldest-pending-manager"))

	owner := replicaOwner(t)
	// Each company's catalogue: the Company Owner (0), Administrator (10), Sales Manager (20),
	// Team Lead (30), Sales Executive (50) and a custom role (60). The company: 3,300 requests, a tenth
	// of them decided, one per member; 20 others of 3,000 members and 60,000 requests.
	seedtest.OldestPending(ctx, t, owner, company.String(), manager.String())
	pgtest.Analyze(t, owner, "identity.permission_requests", "identity.tenant_memberships", "identity.roles", "identity.role_assignments")
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row of
	// each table, copied from the company
	tail := pgtest.Tail{Seed: "opx", From: 1, To: 5000, Each: 1, Like: company.String()}
	// the rows, their pages, their B-tree heights and their statistics go back with the test
	pgtest.SeedTail(t, owner, tail, "identity.permission_requests", "identity.tenant_memberships", "identity.roles", "identity.role_assignments")

	tid := tenancy.ID(company.String())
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
		require.Equal(t, all.Waiting, read(t, admin, 0, 0).Waiting, "window 0 counts every one")
		none := read(t, admin, 0, 101)
		require.Equal(t, 101, none.Waiting, "counted even when no row is wanted")
		require.Empty(t, none.Requests)

		mine := read(t, permissionrequest.PendingFilter{ReportsTo: memberid.ID(manager.String()), RankBound: true, RankFloor: 20}, 5000, 101)
		require.LessOrEqual(t, mine.Waiting, 40, "only the manager's reports")
		require.NotZero(t, mine.Waiting)
		require.Len(t, mine.Requests, mine.Waiting)
	})

	t.Run("never the caller's own request, never a member the caller does not outrank", func(t *testing.T) { // arch-test:serial — reads the rows this test seeded
		one := uuid.MustParse(pgtest.Company("opcm", 2))
		unbound := read(t, permissionrequest.PendingFilter{}, 0, 5000).Waiting
		mineOut := read(t, permissionrequest.PendingFilter{Excluding: memberid.ID(one.String())}, 0, 5000).Waiting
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
			rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(company.String()))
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
