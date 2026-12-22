//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds 60,000 tasks in one statement as the schema owner and reads the plans of the
// SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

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

// The two reads the web handover pages need, as the app role under RLS, on the shipped SQL:
// a lead's tasks (lead_id filter) and the open tasks of a company (open filter). Both must use their
// index under a custom AND a generic plan; the lead read has a statement of its own so a generic plan
// cannot fold its lead predicate into a "$n IS NULL OR ..." catch-all.
func TestWorkItemWebReads_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// the rows, their pages and their statistics go back: the other plan gates of the package read the table
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one task
	tail := pgtest.Tail{Seed: "wt", From: 6, To: 5005, Each: 1, Like: pgtest.Company("wt", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "tasks.work_items", Where: "tenant_id IN (SELECT md5('wt' || g)::uuid FROM generate_series(0, 5) g)"},
		tail.Rows("tasks.work_items"))

	// 6 companies x 10,000 tasks; 1 in 10 is open (the rest are finished), 3,000 leads
	_, err = owner.Exec(ctx, `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id, lead_id)
		SELECT gen_random_uuid(), md5('wt' || (g % 6))::uuid, 'follow_up', 'medium',
		       CASE WHEN g % 10 = 0 THEN 'pending' ELSE 'completed' END, 'Call',
		       md5('wa' || (g % 400))::uuid, md5('wb' || (g % 50))::uuid,
		       now() + (g || ' minutes')::interval, now(), md5('wb' || (g % 50))::uuid, md5('wl' || (g % 3000))::uuid
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "tasks.work_items") // and analysed
	var tenantID, leadID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('wt0')::uuid, md5('wl0')::uuid`).Scan(&tenantID, &leadID))

	for _, tc := range []struct {
		name, statement string
		named           map[string]any
		index           string
	}{
		{"a lead's tasks", "ListLeadWorkItemsPage", map[string]any{"lead_id": leadID, "open_only": false, "page_size": 51},
			"idx_tasks_work_items_tenant_lead"},
		// without_lead is a NOT NULL argument the web list always sends as false (only the hand-over
		// and the bulk reassign set it); planned as NULL it would be a "lead_id IS NULL" filter the web never asks for
		{"the open tasks of the company", "ListWorkItemsPage", map[string]any{"open_only": true, "without_lead": false, "page_size": 51},
			"idx_tasks_tenant_open_due_id"},
	} {
		// arch-test:serial — the give-back vacuums the shared tables from a cleanup, so this test has to finish in Phase 1, not beside the package's parallel tests
		t.Run(tc.name, func(t *testing.T) {
			st := pgtest.ShippedStatement(t, "sql/work_items.sql", tc.statement)
			args := st.Args(t, []any{tenantID}, tc.named)
			// the open filter keeps its partial index only when the planner KNOWS open_only is true
			// (a custom plan); a generic plan falls back to the ordered tenant index, never a Seq Scan
			modes := map[string]func(pgx.Tx) (string, error){
				"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
				"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
			}
			for mode, plan := range modes {
				tx, err := sharedPG.Pool().Begin(ctx)
				require.NoError(t, err)
				rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
				got, err := plan(tx)
				require.NoError(t, tx.Rollback(ctx))
				require.NoError(t, err)
				require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
				if mode == "custom" || tc.statement == "ListLeadWorkItemsPage" {
					require.Contains(t, got, tc.index, "%s plan does not use %s:\n%s", mode, tc.index, got)
				}
			}
		})
	}
}
