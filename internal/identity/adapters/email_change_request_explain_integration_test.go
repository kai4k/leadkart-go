//go:build integration

// arch-test:no-timeout-needed — uses the shared pgtest container (per-package); pgxpool
//   internal conn timeouts + package-level `task ci:test:int -timeout=15m` already bound execution.
//
// arch-test:no-synctest — real Postgres planner; no time-dependent logic.
//
// Serial on purpose: the plan gate bulk-loads requests and runs ANALYZE as the owner; the
// planner statistics are shared by every test (see keyset_explain_integration_test.go).
//
// EXPLAIN gate (ADR 0078): each email-change request list plans on its own index.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The three lists plan on their own indexes under a custom and a generic plan, with real statistics
// over 6,000 decided requests of 40 companies beside a few hundred pending ones.
func TestEmailChangeRequestLists_UseTheirIndexes(t *testing.T) {
	w := newECRWorld(t)
	pool := repoFixture(t)
	ctx := t.Context()
	tn := seedTenant(t, w.tenants)
	tid := uuid.MustParse(tn.ID().String())

	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`) // no FK triggers for the synthetic rows
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.email_change_requests (id, tenant_id, created_by_membership_id, person_id,
		current_email, new_email, reason, approver, state, decided_by_operator_id, decided_at, created_at, updated_at)
		SELECT md5('ecd' || g)::uuid, CASE WHEN g % 40 = 0 THEN $1::uuid ELSE md5('ect' || (g % 40))::uuid END,
		       md5('ecm' || (g % 900))::uuid, md5('ecp' || g)::uuid, 'a' || g || '@x.test', 'b' || g || '@x.test', 'r',
		       CASE WHEN g % 7 = 0 THEN 'platform' ELSE 'company' END, 'approved', md5('eco' || g)::uuid,
		       now() - (g || ' minutes')::interval, now() - (g || ' minutes')::interval, now()
		FROM generate_series(1, 6000) g`, tid)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.email_change_requests (id, tenant_id, created_by_membership_id, person_id,
		current_email, new_email, reason, approver, state, created_at, updated_at)
		SELECT md5('ecq' || g)::uuid, CASE WHEN g % 10 = 0 THEN $1::uuid ELSE md5('ect' || (g % 40))::uuid END,
		       md5('ecn' || g)::uuid, md5('ecr' || g)::uuid, 'c' || g || '@x.test', 'd' || g || '@x.test', 'r',
		       CASE WHEN g % 5 = 0 THEN 'platform' ELSE 'company' END, 'pending',
		       now() - (g || ' seconds')::interval, now()
		FROM generate_series(1, 300) g`, tid)
	require.NoError(t, err)
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one request
	tail := pgtest.Tail{Seed: "ecx", From: 1, To: 5000, Each: 1, Like: tid.String()}
	// the rows go back with the test: the shared table's pages and statistics are every later gate's
	sharedPG.GiveBack(t, pgtest.Rows{Table: "identity.email_change_requests", Where: `id IN
		(SELECT md5('ecd' || g)::uuid FROM generate_series(1, 6000) g UNION ALL SELECT md5('ecq' || g)::uuid FROM generate_series(1, 300) g)`},
		tail.Rows("identity.email_change_requests"))
	pgtest.SeedTail(t, owner, tail, "identity.email_change_requests") // and analysed

	far := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	// The pending queues read a partial index over the pending rows only, a handful by nature: a
	// small sort of what it returns is the planner's fair choice there. The requester's history
	// grows with time, so it must walk its index in order.
	cases := []struct {
		name, index       string
		platform, ordered bool
		args              map[string]any
	}{
		{"ListPendingEmailChangeRequestsInTenantPage", "idx_email_change_requests_queue", false, false,
			map[string]any{"approver": "company", "tenant_id": tid, "after_at": time.Time{}, "after_id": uuid.Nil, "row_limit": 51}},
		// Filtered to one approver, the company queue's index (approver leading) serves it as well:
		// both are partial indexes over the pending rows.
		{"ListPendingEmailChangeRequestsAllPage", "idx_email_change_requests_platform_queue|idx_email_change_requests_queue", true, false,
			map[string]any{"approver": "platform", "after_at": time.Time{}, "after_id": uuid.Nil, "row_limit": 51}},
		// The staff queue unfiltered (the default since review ACR-M4): every approver.
		{"ListPendingEmailChangeRequestsAllPage", "idx_email_change_requests_platform_queue", true, false,
			map[string]any{"approver": nil, "after_at": time.Time{}, "after_id": uuid.Nil, "row_limit": 51}},
		{"ListEmailChangeRequestsByRequesterPage", "idx_email_change_requests_requester", false, true,
			map[string]any{"tenant_id": tid, "requester": uuid.MustParse("0190f1e2-0000-7000-8000-000000000001"), "before_at": far, "before_id": uuid.Max, "row_limit": 51}},
	}
	for _, tc := range cases {
		st := pgtest.ShippedStatement(t, "sql/email_change_requests.sql", tc.name)
		args := st.Args(t, nil, tc.args)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := pool.Begin(ctx)
			require.NoError(t, err)
			if tc.platform {
				rlstest.SetSessionPlatformLocal(t, ctx, dbtx)
			} else {
				rlstest.SetSessionTenant(t, ctx, dbtx, tn.ID().String())
			}
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			usesOne := false
			for _, index := range strings.Split(tc.index, "|") {
				usesOne = usesOne || strings.Contains(got, `"Index Name": "`+index+`"`)
			}
			require.True(t, usesOne, "%s %s plan does not use %s:\n%s", tc.name, mode, tc.index, got)
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s %s plan scans the table:\n%s", tc.name, mode, got)
			if tc.ordered {
				require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts instead of walking the index:\n%s", tc.name, mode, got)
			}
		}
	}
}
