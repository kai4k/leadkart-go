//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the dead-letter gauge's count is planned with realistic
// statistics, under a custom and a generic plan.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:raw-sql-justified — seeds 50,000 dead letters (most replayed) as the schema owner and plans the
//   SHIPPED gauge statement.

package messaging_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The gauge reads only the window: it walks idx_dead_letter_time from the window's start and probes the
// replay's unique key per dead letter, never scanning either table, over a history of 50,000
// dead letters (most of them replayed, all but a few hundred older than the window).
func TestDeadLetterGauges_PlanUsesTheTimeIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "common.dead_letter_replay", Where: `handler_name LIKE 'plan.gate.%'`},
		pgtest.Rows{Table: "common.dead_letter", Where: `handler_name LIKE 'plan.gate.%'`})
	_, err = owner.Exec(ctx, `INSERT INTO common.dead_letter (id, topic, handler_name, message_id, reason, payload, metadata, dead_lettered_at)
		SELECT md5('dl' || g)::uuid, 'plan.events', 'plan.gate.' || (g % 40), 'm' || g, 'boom', '\x7b7d', '{}',
		       CASE WHEN g % 1000 = 0 THEN now() - (g / 1000) * interval '12 hours' ELSE now() - interval '31 days' - g * interval '1 minute' END
		FROM generate_series(1, 50000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO common.dead_letter_replay (id, dead_letter_id, message_id, handler_name, replayed_at)
		SELECT gen_random_uuid(), md5('dl' || g)::uuid, 'm' || g, 'plan.gate.' || (g % 40), now()
		FROM generate_series(1, 50000) g WHERE g % 10 <> 0`)
	require.NoError(t, err)
	sharedPG.Analyze(t, "common.dead_letter", "common.dead_letter_replay")

	st := pgtest.ShippedStatement(t, "sql/dead_letter_gauges.sql", "CountUnreplayedDeadLetters")
	args := st.Args(t, []any{time.Now().Add(-30 * 24 * time.Hour).UTC()}, nil)
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Equal(t, []string{"dead_letter_replay_dead_letter_id_key", "idx_dead_letter_time"}, pgtest.IndexNames(got),
			"%s plan reads another index:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans a table:\n%s", mode, got)
		// The only order the read needs is the GROUP BY of the window's rows (a sort or a hash of a few dead letters);
		// the walk itself is bounded by the window, never the history.
		require.Contains(t, got, `"Index Cond": "(dead_lettered_at >= `, "%s plan does not bound the walk by the window:\n%s", mode, got)
	}
}
