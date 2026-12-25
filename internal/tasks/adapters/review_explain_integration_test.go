//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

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
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The review queue, its count, the reminder scan and the series reads each walk their own index, custom
// and generic plan, on the shipped SQL.
func TestReviewReminderAndSeriesReads_UseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	// 1 in 100 waits on a review, 1 in 100 still waits on its reminder
	_, err = owner.Exec(ctx, `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at,
		 created_by_membership_id, review_required, reviewer_membership_id, remind_before_minutes)
		SELECT gen_random_uuid(), md5('rv' || (g % 6))::uuid, 'manual', 'medium',
		       CASE g % 100 WHEN 0 THEN 'in_review' WHEN 1 THEN 'pending' ELSE 'completed' END, 'Count',
		       md5('ra' || (g % 400))::uuid, md5('rb' || (g % 50))::uuid,
		       now() + (g || ' minutes')::interval, now(), md5('rb' || (g % 50))::uuid,
		       g % 100 = 0, CASE WHEN g % 100 = 0 THEN md5('rr' || (g % 6))::uuid END,
		       CASE WHEN g % 100 = 1 THEN 1440 ELSE 0 END
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO tasks.task_series
		(id, tenant_id, title, type, priority, assignee_membership_id, recurrence, due_minute, starts_on, next_on, active, created_by_membership_id, created_at)
		SELECT gen_random_uuid(), md5('rv' || (g % 6))::uuid, 'Count ' || g, 'manual', 'medium', md5('ra' || (g % 400))::uuid,
		       'daily', 600, DATE '2020-01-01', DATE '2020-01-01' + (g % 5000), g % 3 = 0, md5('rb' || (g % 50))::uuid, now()
		FROM generate_series(1, 30000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE tasks.work_items, tasks.task_series`)
	require.NoError(t, err)
	var tenantID, reviewer uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rv0')::uuid, md5('rr0')::uuid`).Scan(&tenantID, &reviewer))

	for _, tc := range []struct {
		file, statement, index string
		platform               bool
		named                  map[string]any
	}{
		{"sql/work_item_reviews.sql", "CountToReview", "idx_tasks_work_items_review", false, map[string]any{"reviewer": reviewer}},
		{"sql/work_item_reviews.sql", "ListReviewQueue", "idx_tasks_work_items_review", false, map[string]any{
			"reviewer": reviewer, "types": "{}", "priorities": "{}", "assignees": "{}", "page_size": 51,
		}},
		{"sql/work_item_reviews.sql", "ListDueSoon", "idx_tasks_work_items_remind", true, map[string]any{"as_of": time.Now(), "lim": 500}},
		{"sql/task_series.sql", "ListTaskSeriesByNext", "idx_tasks_series_next", false, map[string]any{
			"assignees": "{}", "after_next": time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), "after_id": uuid.Nil, "page_size": 51,
		}},
		{"sql/task_series.sql", "ListTaskSeriesByTitle", "idx_tasks_series_title", false, map[string]any{
			"assignees": "{}", "after_title": "", "after_id": uuid.Nil, "page_size": 51,
		}},
		{"sql/task_series.sql", "ListDueTaskSeries", "idx_tasks_series_due", true, map[string]any{"as_of": time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC), "lim": 500}},
	} {
		t.Run(tc.statement, func(t *testing.T) {
			t.Parallel()
			st := pgtest.ShippedStatement(t, tc.file, tc.statement)
			if !tc.platform {
				tc.named["tenant_id"] = tenantID
			}
			args := st.Args(t, nil, tc.named)
			for mode, plan := range map[string]func(context.Context, pgx.Tx, ...any) (string, error){"custom": st.Plan, "generic": st.GenericPlan} {
				tx, err := sharedPG.Pool(t).Begin(ctx)
				require.NoError(t, err)
				if tc.platform {
					rlstest.SetSessionPlatformLocal(t, ctx, tx)
				} else {
					rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
				}
				got, err := plan(ctx, tx, args...)
				require.NoError(t, tx.Rollback(ctx))
				require.NoError(t, err)
				require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
				require.Contains(t, got, tc.index, "%s plan does not use %s:\n%s", mode, tc.index, got)
			}
		})
	}
}
