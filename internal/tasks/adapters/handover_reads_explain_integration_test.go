//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 tasks, their assignment history and the lead owners in
// single statements as the schema owner and reads the plans of the SHIPPED statement text (read out of
// the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
)

// seedHandoverTasks seeds 6 companies x 10,000 tasks (1 in 10 open) over 400 assignees, each task with
// the history row of its one assignment, and in company 0 a leaver who holds 300 open tasks: 100 on no
// lead, 100 on leads others own, 100 on leads they own themself; a hand-over batch moved 500 tasks from
// them. It returns company 0, the batch, the leaver and five candidates.
func seedHandoverTasks(t *testing.T, seed string) (company, batch, leaver uuid.UUID, cands []string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 5) g)`
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row of
	// each table, copied from company 0
	tail := pgtest.Tail{Seed: seed, From: 6, To: 5005, Each: 1, Like: pgtest.Company(seed, 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "tasks.work_item_assignment_history", Where: seeded, Args: []any{seed}}, tail.Rows("tasks.work_item_assignment_history"),
		pgtest.Rows{Table: "tasks.lead_owner", Where: seeded, Args: []any{seed}}, tail.Rows("tasks.lead_owner"),
		pgtest.Rows{Table: "tasks.work_items", Where: seeded, Args: []any{seed}}, tail.Rows("tasks.work_items"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || '0')::uuid, md5($1::text || 'batch')::uuid, md5($1::text || 'leaver')::uuid`, seed).Scan(&company, &batch, &leaver))
	_, err = owner.Exec(ctx, `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id, lead_id)
		SELECT md5($1::text || 'task' || g)::uuid, md5($1::text || (g % 6))::uuid, 'follow_up', 'medium',
		       CASE WHEN g % 10 = 0 THEN 'pending' ELSE 'completed' END, 'Call',
		       md5($1::text || 'to' || (g % 400))::uuid, md5($1::text || 'by')::uuid,
		       now() + (g || ' minutes')::interval, now(), md5($1::text || 'by')::uuid,
		       CASE WHEN g % 3 = 0 THEN NULL ELSE md5($1::text || 'lead' || (g % 3000))::uuid END
		FROM generate_series(1, 60000) g`, seed)
	require.NoError(t, err)
	// the leaver's 300 open tasks in company 0
	_, err = owner.Exec(ctx, `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id, lead_id)
		SELECT gen_random_uuid(), $2::uuid, 'follow_up', 'medium', 'pending', 'Call', $3::uuid, md5($1::text || 'by')::uuid,
		       now() + (g || ' minutes')::interval, now(), md5($1::text || 'by')::uuid,
		       CASE WHEN g % 3 = 0 THEN NULL WHEN g % 3 = 1 THEN md5($1::text || 'others' || g)::uuid ELSE md5($1::text || 'own' || g)::uuid END
		FROM generate_series(1, 300) g`, seed, company, leaver)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO tasks.lead_owner (tenant_id, lead_id, assignee_membership_id, assignment_version, assigned_at)
		SELECT md5($1::text || (g % 6))::uuid, md5($1::text || 'lead' || g)::uuid, md5($1::text || 'to' || (g % 400))::uuid, 1, now() FROM generate_series(1, 18000) g
		UNION ALL
		SELECT $2::uuid, md5($1::text || 'others' || g)::uuid, md5($1::text || 'to' || (g % 400))::uuid, 1, now() FROM generate_series(1, 300) g WHERE g % 3 = 1
		UNION ALL
		SELECT $2::uuid, md5($1::text || 'own' || g)::uuid, $3::uuid, 1, now() FROM generate_series(1, 300) g WHERE g % 3 = 2`, seed, company, leaver)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO tasks.work_item_assignment_history
		(id, tenant_id, work_item_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, reason, batch_id, assigned_at)
		SELECT gen_random_uuid(), md5($1::text || (g % 6))::uuid, md5($1::text || 'task' || g)::uuid,
		       CASE WHEN g % 6 = 0 AND g % 12 = 0 AND g <= 6000 THEN md5($1::text || 'leaver')::uuid END,
		       md5($1::text || 'to' || (g % 400))::uuid, md5($1::text || 'by')::uuid, 'assigned',
		       CASE WHEN g % 6 = 0 AND g % 12 = 0 AND g <= 6000 THEN md5($1::text || 'batch')::uuid END,
		       now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`, seed)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "tasks.work_items", "tasks.lead_owner", "tasks.work_item_assignment_history") // and analysed
	for i := range 5 {
		var c uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'to' || $2::int)::uuid`, seed, i*30).Scan(&c)) // open tasks in company 0
		cands = append(cands, c.String())
	}
	return company, batch, leaver, cands
}

// LVR-I5, LVR-I7, LVR-M3, LVR-M5: every read of a hand-over of tasks is exactly its own indexes under a
// custom AND a generic plan (no other index stands in, no sequential scan).
func TestHandoverTaskReads_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	company, batch, leaver, cands := seedHandoverTasks(t, "tx")
	cases := map[string][]string{
		"HandoverTaskLoads":          {"idx_tasks_assignee_due", "idx_work_item_assignment_history_assignee_assigned"},
		"HandoverTaskBatch":          {"idx_work_item_assignment_history_tenant_batch"},
		"HandoverTasksOnOthersLeads": {"idx_tasks_assignee_due", "lead_owner_pkey"},
		"HandoverTasksLeftWith":      {"idx_tasks_assignee_due", "lead_owner_pkey"},
	}
	named := map[string]any{
		"tenant_id": company, "members": cands, "batch_id": batch, "from_member": leaver, "receivers": cands,
		"member": leaver, "page_size": 200,
	}
	for name, want := range cases {
		st := pgtest.ShippedStatement(t, "sql/handover.sql", name)
		args := st.Args(t, nil, named)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, tx, company.String())
			got, err := plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			require.Equal(t, want, pgtest.IndexNames(got), "%s %s plan:\n%s", name, mode, got)
			require.NotContains(t, got, "Seq Scan", "%s %s plan scans a whole table", name, mode)
		}
	}
}

// The reads answer what the rows say: the batch's moves from the leaver, every candidate's open tasks,
// the leaver's tasks on leads others own (each with that owner), and what this job leaves counted.
func TestHandoverTaskReads_AnswerWhatTheRowsSay(t *testing.T) {
	ctx := t.Context()
	company, batch, leaver, cands := seedHandoverTasks(t, "tr")
	pool := sharedPG.Pool()
	reads := adapters.NewHandoverReadsPG(pool, pg.NewTransactor(pool))
	tid := tenant.ID(company.String())

	b, err := reads.TaskBatch(ctx, tid, batch.String(), leaver.String(), cands)
	require.NoError(t, err)
	require.Equal(t, 500, b.Moved, "the batch's rows of this company that took a task from the leaver")
	require.Contains(t, cands, b.FirstReceiver)

	loads, err := reads.TaskLoads(ctx, tid, cands)
	require.NoError(t, err)
	for _, c := range cands {
		require.Positive(t, loads[c].Open, "candidate %s holds open tasks", c)
		require.False(t, loads[c].LastAssignedAt.IsZero(), "candidate %s was given a task", c)
	}
	held, err := reads.TasksOnOthersLeads(ctx, tid, leaver.String(), 1000)
	require.NoError(t, err)
	require.Len(t, held, 100, "the leaver's open tasks on leads others own")
	left, err := reads.TasksLeftWith(ctx, tid, leaver.String())
	require.NoError(t, err)
	require.Equal(t, 200, left, "the tasks on no lead and on others' leads; the own lead's follow the lead")
}
