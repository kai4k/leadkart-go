//go:build integration

// arch-test:raw-sql-justified — plan gate: seeds tens of thousands of notifications straight into the
// table to give the planner realistic statistics (a recipient who dismissed nearly everything), which
// no typed helper can do at that size.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
// `task ci:test:int -timeout=15m` bound execution.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestInbox_TheLiveListWalksThePartialIndexUnderCustomAndGenericPlans (GOR-I5): the default inbox of a
// recipient who has dismissed almost everything reads off idx_notifications_recipient_live_keyset (which
// holds no dismissed row), in order (no Sort) and with no Seq Scan, both as a custom plan and as the
// generic plan pgx switches to after five executions: a page never steps over the dismissed rows, so
// its cost does not grow with them. Statistics: the recipient has 30,000 dismissed notifications and
// 40 live ones; 60 colleagues hold 30,000 more, most of them dismissed too (the daily stock and
// receivable alerts are what people dismiss in bulk).
func TestInbox_TheLiveListWalksThePartialIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	heavy := uuid.New()

	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// the company's 60,040 rows go back with their pages and statistics: the package's other gates share the table
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one notification
	tail := pgtest.Tail{Seed: "ntx", From: 1, To: 5000, Each: 1, Like: tid.String()}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "notifications.notifications", Where: `tenant_id = $1::uuid`, Args: []any{tid.String()}},
		tail.Rows("notifications.notifications"))
	_, err = owner.Exec(ctx, `INSERT INTO notifications.notifications (id, tenant_id, recipient_membership_id, category, title, state, created_at)
		SELECT gen_random_uuid(), $1::uuid, $2::uuid, 'stock_expiring', 'Batch expiring',
		       CASE WHEN g % 750 = 0 THEN 'unread' ELSE 'dismissed' END, timestamptz '2026-01-01' + g * interval '17 minutes'
		FROM generate_series(1, 30040) g`, tid.String(), heavy)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO notifications.notifications (id, tenant_id, recipient_membership_id, category, title, state, created_at)
		SELECT gen_random_uuid(), $1::uuid, md5('nr' || (g % 60))::uuid, 'stock_below_reorder', 'Below reorder',
		       CASE WHEN g % 5 = 0 THEN 'read' ELSE 'dismissed' END, timestamptz '2026-01-01' + g * interval '9 minutes'
		FROM generate_series(1, 30000) g`, tid.String())
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "notifications.notifications") // and analysed

	st := pgtest.ShippedStatement(t, "sql/notifications.sql", "ListLiveNotificationsForRecipientPage")
	args := st.Args(t, []any{tid.String(), heavy.String()}, map[string]any{
		"state_filter": "", "category_filter": "",
		"cursor_created_at": "9999-12-31T23:59:59Z", "cursor_id": "ffffffff-ffff-ffff-ffff-ffffffffffff", "limit": 21,
	})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := pool.Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Equal(t, []string{"idx_notifications_recipient_live_keyset"}, pgtest.IndexNames(got), "%s plan reads another index:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table", mode)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s plan sorts instead of walking the index in order", mode)
	}
}
