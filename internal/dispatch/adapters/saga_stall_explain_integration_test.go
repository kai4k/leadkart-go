//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the dispatch saga's stall count (leadkart.saga.stalled) is planned
// as the platform, with realistic statistics, under a custom and a generic plan.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:raw-sql-reason — seeds 25,000 notes as the schema owner (FK triggers off: the plan, not the note
//   graph, is under test) and plans the SHIPPED statement.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The count reads only the notes dispatching, from its partial index, without touching the table: an Index Only
// Scan, never a scan of the history (5 companies of 5,000 notes, one open note in 100 and one dispatching in 500
// among them, beside 5,000 companies of one).
func TestSagaStallPG_PlanReadsOnlyThePendingIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: "ss", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ss", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "dispatch.consignment_notes", Where: `tenant_id IN (SELECT md5('ss' || g)::uuid FROM generate_series(0, 4) g)`},
		tail.Rows("dispatch.consignment_notes"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// the open notes are the mix a live book carries: one note in 100 waiting to be sent (never requested, so no
	// dispatch clock), one in 500 dispatching (requested 0-9 minutes ago), the rest delivered — a delivered note
	// was requested once, so it keeps its last attempt. The mix is part of what the gate prices: a seed whose open
	// notes were all dispatching left idx_cn_tenant_lead_waiting holding exactly the dispatching set, the one case
	// where reading it whole beside the pending index prices as cheap as the index-only read (the migration's
	// promise: the count reads the few in flight, never the history).
	_, err = owner.Exec(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
	        created_at, packed_at, created_by_membership_id, dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by)
		SELECT gen_random_uuid(), md5('ss' || (g % 5))::uuid, gen_random_uuid(), gen_random_uuid(),
		       CASE WHEN g % 500 = 0 THEN 'dispatching' WHEN g % 100 = 0 THEN 'pending' ELSE 'delivered' END, 'BlueDart', 'D-' || g, 1, 1000,
		       now() - (g || ' minutes')::interval, now() - (g || ' minutes')::interval, gen_random_uuid(),
		       CASE WHEN g % 100 = 0 AND g % 500 <> 0 THEN NULL ELSE gen_random_uuid() END,
		       CASE WHEN g % 100 = 0 AND g % 500 <> 0 THEN NULL ELSE now() - ((g % 10) || ' minutes')::interval - (g || ' seconds')::interval END,
		       CASE WHEN g % 100 = 0 AND g % 500 <> 0 THEN NULL ELSE gen_random_uuid() END
		FROM generate_series(1, 25000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "dispatch.consignment_notes")
	_, err = owner.Exec(ctx, `VACUUM ANALYZE dispatch.consignment_notes`) // an index-only read needs the visibility map
	require.NoError(t, err)

	st := pgtest.ShippedStatement(t, "sql/saga_stall.sql", "CountStalledDispatches")
	args := st.Args(t, nil, map[string]any{"cutoff": time.Now().Add(-5 * time.Minute).UTC()})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionPlatformLocal(t, ctx, dbtx)
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Equal(t, []string{"idx_cn_dispatching_requested"}, pgtest.IndexNames(got), "%s plan reads another index:\n%s", mode, got)
		require.Contains(t, got, `"Node Type": "Index Only Scan"`, "%s plan reads the table:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table:\n%s", mode, got)
	}
}
