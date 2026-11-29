//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — seeds 40,000 approval requests in one statement as the schema owner (FK
// triggers off: the plan, not the quotation graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The approval boxes read their partial indexes under a custom and a generic plan, with realistic
// statistics (5 companies, 8,000 requests each, one in ten still pending): the decide box through
// (tenant, kind, created_at, id) WHERE pending, the requester's own box through (tenant, requester,
// created_at, id).
func TestApprovalBoxes_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		_, _ = owner.Exec(done, `DELETE FROM orders.approval_requests WHERE tenant_id IN (SELECT md5('ap' || g)::uuid FROM generate_series(0, 4) g)`)
		_, _ = owner.Exec(done, `ANALYZE orders.approval_requests`)
		_ = owner.Close(done)
	})
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.approval_requests (id, tenant_id, kind, quotation_id, revision_number,
			requested_value, limit_at_request, requester_membership_id, requester_rank, reason, state, created_at,
			subject_ref, customer_lead_id, decided_at, decided_by_membership_id, decision_reason)
		SELECT gen_random_uuid(), md5('ap' || (g % 5))::uuid, 'discount', gen_random_uuid(), 1,
		       800, 500, md5('am' || (g % 200))::uuid, 50, 'matching the distributor rate',
		       CASE WHEN g % 10 = 0 THEN 'pending' ELSE 'rejected' END, now() - (g || ' minutes')::interval,
		       'QT-' || g, gen_random_uuid(),
		       CASE WHEN g % 10 = 0 THEN NULL ELSE now() END, CASE WHEN g % 10 = 0 THEN NULL ELSE gen_random_uuid() END,
		       CASE WHEN g % 10 = 0 THEN '' ELSE 'no' END
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE orders.approval_requests`)
	require.NoError(t, err)
	var tid, requester uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ap0')::uuid, md5('am5')::uuid`).Scan(&tid, &requester))
	first := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		query, index string
		args         map[string]any
	}{
		{"ListDecidableApprovalRequests", "idx_orders_approval_requests_tenant_pending", map[string]any{
			"tenant_id": tid.String(), "kind": "discount", "caller": uuid.NewString(), "caller_rank": 10,
			"bounded": false, "requesters": []string{}, "has_max": true, "max_value": int64(1500),
			"cursor_created_at": first, "cursor_id": uuid.Max.String(), "limit": 26,
		}},
		{"ListMyApprovalRequests", "idx_orders_approval_requests_tenant_requester", map[string]any{
			"tenant_id": tid.String(), "requester": requester.String(), "kind": "",
			"cursor_created_at": first, "cursor_id": uuid.Max.String(), "limit": 26,
		}},
	} {
		st := pgtest.ShippedStatement(t, "sql/approval_requests.sql", tc.query)
		args := st.Args(nil, tc.args)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := ordersPool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			require.Equal(t, []string{tc.index}, pgtest.IndexNames(got), "%s %s plan reads another index:\n%s", tc.query, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table", tc.query, mode)
		}
	}
}
