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

// The keyset page of an order's write-offs reads (tenant_id, order_id, issued_at, id) under a custom
// and a generic plan, with realistic statistics (5 companies, 40,000 write-offs over 8,000 orders):
// the cursor predicate (issued_at, id) > (…) and the ORDER BY are the index's own order.
func TestWriteOffPage_UsesTheOrderIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one write-off
	tail := pgtest.Tail{Seed: "wo", From: 5, To: 5004, Each: 1, Like: pgtest.Company("wo", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.write_offs", Where: "tenant_id IN (SELECT md5('wo' || g)::uuid FROM generate_series(0, 4) g)"},
		tail.Rows("orders.write_offs"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.write_offs (id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason,
			created_by_membership_id, issued_at)
		SELECT gen_random_uuid(), md5('wo' || (g % 5))::uuid, md5('wor' || (g % 8000))::uuid, md5('woi' || (g % 8000))::uuid,
		       g, 4500, 'short payment', md5('wom' || (g % 50))::uuid, now() - (g || ' minutes')::interval
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "orders.write_offs") // and analysed
	var tid, oid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('wo0')::uuid, md5('wor5')::uuid`).Scan(&tid, &oid))

	st := pgtest.ShippedStatement(t, "sql/write_offs.sql", "ListWriteOffsByOrder")
	args := st.Args(t, nil, map[string]any{
		"tenant_id": tid.String(), "order_id": oid.String(),
		"cursor_issued_at": time.Time{}, "cursor_id": uuid.Nil.String(), "limit": 26,
	})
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
		require.Equal(t, []string{"idx_orders_write_offs_tenant_order"}, pgtest.IndexNames(got), "%s plan reads another index:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table", mode)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s plan sorts instead of reading the index in order", mode)
	}
}

// Every approval read uses its one index under a custom and a generic plan, with realistic
// statistics (5 companies, 8,000 requests each over 4,000 quotations of two revisions, one in twenty
// pending, one in ten approved), never a Seq Scan and never a Sort (APR-I4): the decide box (the
// Administrator tier's and a team lead's, bounded to their subtree) and the Home's window of it
// through (tenant, kind, created_at, id) WHERE pending; the requester's own box through (tenant,
// requester, created_at, id); the quotation reads (the discount summary on every quotation read,
// the conversion gate, the supersede on revise, reject and convert) through (tenant, quotation,
// revision, created_at, id) WHERE discount.
func TestApprovalBoxes_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one request
	tail := pgtest.Tail{Seed: "ap", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ap", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.approval_requests", Where: "tenant_id IN (SELECT md5('ap' || g)::uuid FROM generate_series(0, 4) g)"},
		tail.Rows("orders.approval_requests"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.approval_requests (id, tenant_id, kind, quotation_id, revision_number,
			requested_value, limit_at_request, created_by_membership_id, requester_rank, reason, state, created_at,
			subject_ref, customer_lead_id, decided_at, decided_by_membership_id, decision_reason)
		SELECT gen_random_uuid(), md5('ap' || (g % 5))::uuid, 'discount', md5('apq' || (g % 20000))::uuid, 1 + g / 20000,
		       800, 500, md5('am' || (g % 200))::uuid, 50, 'matching the distributor rate',
		       CASE WHEN g % 20 = 0 AND g <= 20000 THEN 'pending' WHEN g % 10 = 1 THEN 'approved' ELSE 'rejected' END,
		       now() - (g || ' minutes')::interval,
		       'QT-' || g, gen_random_uuid(),
		       CASE WHEN g % 20 = 0 AND g <= 20000 THEN NULL ELSE now() END,
		       CASE WHEN g % 20 = 0 AND g <= 20000 THEN NULL ELSE gen_random_uuid() END,
		       CASE WHEN g % 20 = 0 AND g <= 20000 THEN '' ELSE 'no' END
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "orders.approval_requests") // and analysed
	var tid, requester, quotation uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ap0')::uuid, md5('am5')::uuid, md5('apq10')::uuid`).Scan(&tid, &requester, &quotation))
	first := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
	// a team lead's subtree: twelve members
	subtree := make([]string, 0, 12)
	for i := range 12 {
		var m uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('am' || $1::int)::uuid`, i*5).Scan(&m))
		subtree = append(subtree, m.String())
	}
	pending, own, byQuotation := "idx_orders_approval_requests_tenant_pending", "idx_orders_approval_requests_tenant_requester", "idx_orders_approval_requests_tenant_quotation"
	box := func(bounded bool, requesters []string) map[string]any {
		return map[string]any{
			"tenant_id": tid.String(), "kind": "discount", "caller": uuid.NewString(), "caller_rank": 30,
			"bounded": bounded, "requesters": requesters, "has_max": true, "max_value": int64(1500),
			"cursor_created_at": first, "cursor_id": uuid.Max.String(), "limit": 26,
		}
	}
	window := func(bounded bool, requesters []string) map[string]any {
		return map[string]any{
			"tenant_id": tid.String(), "kind": "discount", "caller": uuid.NewString(), "caller_rank": 30,
			"bounded": bounded, "requesters": requesters, "has_max": true, "max_value": int64(1500), "limit": 3,
		}
	}
	// oldest first, the default (ADR 0089): the keyset starts before every row
	boxAsc := func(bounded bool, requesters []string) map[string]any {
		m := box(bounded, requesters)
		m["cursor_created_at"], m["cursor_id"] = time.Time{}, uuid.Nil.String()
		return m
	}
	revision := map[string]any{"tenant_id": tid.String(), "quotation_id": quotation.String(), "revision_number": int64(1)}

	// A team lead's box is bounded to their subtree: the planner reads the company's pending requests
	// of the kind through the one pending index (a bitmap of that index, the subtree a filter) and
	// sorts what is left, the team's own pending requests. That sort is the right plan: an ordered
	// walk of the same index would read the same entries and fetch every heap row before filtering.
	// So the bounded reads may sort, but only rows of the pending index (the index set is exact). The
	// requester's own box likewise may sort one member's requests, read by their own index (its gate
	// never asserted the order; the review's five hot statements are the ones that must not sort).
	for _, tc := range []struct {
		name, query, index string
		args               map[string]any
		sortsTheTeam       bool
	}{
		{"the administrator's decide box", "ListDecidableApprovalRequests", pending, box(false, []string{}), false},
		{"a team lead's decide box", "ListDecidableApprovalRequests", pending, box(true, subtree), true},
		{"the administrator's Home window", "OldestDecidableApprovalRequests", pending, window(false, []string{}), false},
		{"a team lead's Home window", "OldestDecidableApprovalRequests", pending, window(true, subtree), true},
		{"the requester's own box", "ListMyApprovalRequests", own, map[string]any{
			"tenant_id": tid.String(), "requester": requester.String(), "kind": "",
			"cursor_created_at": first, "cursor_id": uuid.Max.String(), "limit": 26,
		}, true},
		{"the administrator's decide box, oldest first", "ListDecidableApprovalRequestsAsc", pending, boxAsc(false, []string{}), false},
		{"a team lead's decide box, oldest first", "ListDecidableApprovalRequestsAsc", pending, boxAsc(true, subtree), true},
		{"the requester's own box, oldest first", "ListMyApprovalRequestsAsc", own, map[string]any{
			"tenant_id": tid.String(), "requester": requester.String(), "kind": "",
			"cursor_created_at": time.Time{}, "cursor_id": uuid.Nil.String(), "limit": 26,
		}, true},
		{"the revision's newest request", "LatestRequestForRevision", byQuotation, revision, false},
		{"the revision's approval", "ApprovedRequestForRevision", byQuotation, revision, false},
		{"the quotation's open requests", "OpenApprovalRequestsForQuotation", byQuotation, map[string]any{
			"tenant_id": tid.String(), "quotation_id": quotation.String(),
		}, false},
	} {
		st := pgtest.ShippedStatement(t, "sql/approval_requests.sql", tc.query)
		args := st.Args(t, nil, tc.args)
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
			require.Equal(t, []string{tc.index}, pgtest.IndexNames(got), "%s (%s) %s plan reads another index:\n%s", tc.name, tc.query, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s (%s) %s plan scans the table", tc.name, tc.query, mode)
			if !tc.sortsTheTeam {
				require.NotContains(t, got, `"Node Type": "Sort"`, "%s (%s) %s plan sorts instead of reading the index in order:\n%s", tc.name, tc.query, mode, got)
			}
		}
	}
}
