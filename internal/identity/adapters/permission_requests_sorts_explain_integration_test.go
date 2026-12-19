//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 9,000 permission requests, 2,000 memberships and a tail of 5,000 small companies in
// bulk statements as the schema owner (foreign keys off: the plan, not the graph, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The approver queue reads each direction as a walk of the pending partial index under the list scan budget, never a
// Sort. The gated company holds 5,000 pending requests of 500 members beside four companies of 1,000 and a tail of
// 5,000 companies of one request each.
func TestPermissionRequestQueue_UsesItsIndexPerDirection(t *testing.T) {
	const seed = "prq"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	companies := pgtest.Rows{Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}}
	requestRows, memberRows := companies, companies
	requestRows.Table, memberRows.Table = "identity.permission_requests", "identity.tenant_memberships"
	sharedPG.GiveBack(t, requestRows, memberRows, tail.Rows("identity.permission_requests"))
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// member g of the gated company reports to member g/10: a tree four deep under member 0
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at, reports_to)
		   SELECT md5($1::text || 'm' || g)::uuid, md5($1::text || 'h' || g)::uuid, md5($1::text || 0)::uuid, 'active', now(),
		          CASE WHEN g > 0 THEN md5($1::text || 'm' || (g / 10))::uuid END
		   FROM generate_series(0, 1999) g`,
		// other companies' members, so the membership table is one an index is worth
		`INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at, reports_to)
		   SELECT md5($1::text || 'x' || g)::uuid, md5($1::text || 'y' || g)::uuid, md5($1::text || (1 + g % 4))::uuid, 'active', now(),
		          md5($1::text || 'x' || (g / 10))::uuid
		   FROM generate_series(1, 60000) g`,
		`INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at)
		   SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || CASE WHEN g < 5000 THEN 0 ELSE 1 + g % 4 END)::uuid,
		          md5($1::text || 'm' || (g % 500))::uuid, 'perm.' || g, 7, 'needed for the quarterly close', 'pending',
		          now() - (g || ' minutes')::interval
		   FROM generate_series(0, 8999) g`,
		`ANALYZE identity.tenant_memberships`,
		`ANALYZE identity.permission_requests`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.Seeded(t, owner, "identity.tenant_memberships") // the seed above analysed it
	pgtest.SeedTail(t, owner, tail, "identity.permission_requests")

	tid := pgtest.Company(seed, 0)
	var member, manager string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'm7')::uuid::text, md5($1::text || 'm1')::uuid::text`, seed).Scan(&member, &manager))
	now := time.Now().UTC()
	const index, page = "idx_permission_requests_tenant_pending", 51

	for _, s := range []struct {
		name, statement string
		desc            bool
	}{
		{"oldest", "WalkPendingPermissionRequestsAsc", false},
		{"newest", "WalkPendingPermissionRequestsDesc", true},
	} {
		keyset := "ROW(created_at, id) >"
		cursorAt, cursorID, later := time.Time{}, uuid.Nil, now.Add(-48*time.Hour)
		if s.desc {
			keyset, cursorAt, cursorID, later = "ROW(created_at, id) <", pagination.FirstPageSortValue(), uuid.Max, now.Add(-24*time.Hour)
		}
		var rows []pgtest.SortGateRow
		add := func(name string, atLeast int, set map[string]any) {
			named := map[string]any{"walk_tenant": tid, "created_from": nil, "created_before": nil, "requester_ids": []string{},
				"narrowed": false, "under_ids": []string{}, "scan_budget": pagination.ScanBudget, "page_size": page, "has_residual": false,
				"cursor_at": cursorAt, "cursor_id": cursorID.String()}
			maps.Copy(named, set)
			row := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/permission_requests.sql", s.statement),
				Named: named, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{index},
				ScanBudget: pagination.ScanBudget, StepsColumn: "scanned", PageReads: page, ScanAtLeast: atLeast,
				PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
					t.Helper()
					found := false
					pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
						found = found || (n.IndexName == index && strings.Contains(n.IndexCond, keyset))
					})
					if !found {
						t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", keyset, index, plan)
					}
				}}}
			if atLeast == 0 {
				row.MinMatched = 1
				if set["has_residual"] == true {
					row.PageReads = 0 // a residual reads past the rows it drops
				}
			} else {
				row.PageReads = 0
			}
			rows = append(rows, row)
		}
		add("as it opens", 0, nil)
		add("a later page", 0, map[string]any{"cursor_at": later, "cursor_id": uuid.NewString()})
		from, before := now.Add(-72*time.Hour), now.Add(-24*time.Hour)
		start := map[string]any{"created_from": from, "created_before": before, "cursor_at": from}
		if s.desc {
			start["cursor_at"], start["cursor_id"] = before, uuid.Nil.String()
		}
		add("a range of days", 0, start) // as the repository starts it: at the bound it walks away from
		add("one requester", 0, map[string]any{"requester_ids": []string{member}, "has_residual": true})
		add("a requester who asked nothing", pagination.ScanBudget,
			map[string]any{"requester_ids": []string{uuid.NewString()}, "has_residual": true})
		add("a manager without reports", pagination.ScanBudget, map[string]any{"narrowed": true, "has_residual": true})
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, sharedPG.Pool(), rows)
		})
	}

	ids := make([]string, page)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	t.Run("the page's rows by id and the members under a manager", func(t *testing.T) { // arch-test:serial — shares one seeded company
		pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{
			{Name: "by id", Statement: pgtest.ShippedStatement(t, "sql/permission_requests.sql", "ListPendingPermissionRequestsByIDs"),
				Named: map[string]any{"tenant_id": tid, "ids": ids}, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
				WantIndexes: []string{"permission_requests_pkey"}},
			{Name: "under", Statement: pgtest.ShippedStatement(t, "sql/permission_requests.sql", "ListPermissionRequestUnder"),
				Named: map[string]any{"manager_id": manager}, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
				WantIndexes: []string{"idx_memberships_reports_to"}},
		})
	})
}
