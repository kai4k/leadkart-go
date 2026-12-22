//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds 20,000 rows in one statement as the schema owner and reads the plan of the
// SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Review G4 scope M-10 (ADR 0076 section 6): the list rule "assigned to one of my scope OR assigned
// by me" needs an index on (tenant_id, assigned_by_membership_id) or its OR arm cannot be an index
// scan. Checked on the shipped ListWorkItemsPage, as the orders list indexes were.
func TestWorkItemList_AssignedByArmUsesTheTenantAssignerIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	tid, assigner := uuid.NewString(), uuid.NewString()
	// the rows, their pages and their statistics go back: the other plan gates of the package read the table
	sharedPG.GiveBack(t, pgtest.Rows{Table: "tasks.work_items", Where: "tenant_id = $1::uuid", Args: []any{tid}})
	// 20,000 open tasks of one company: 400 assignees and 400 assigners; the assigner asked for owns 50
	_, err = owner.Exec(ctx, `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), $1::uuid, 'follow_up', 'medium', 'pending', 'Call',
		       md5('to' || (g % 400))::uuid,
		       CASE WHEN g % 400 = 0 THEN $2::uuid ELSE md5('by' || (g % 399))::uuid END,
		       now() + (g || ' minutes')::interval, now(), md5('by' || (g % 399))::uuid
		FROM generate_series(1, 20000) g`, tid, assigner)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE tasks.work_items`)
	require.NoError(t, err)

	st := pgtest.ShippedStatement(t, "sql/work_items.sql", "ListWorkItemsPage")
	args := st.Args(t, []any{tid}, map[string]any{
		"self_assignees":   []pgtype.UUID{mustUUID(t, uuid.NewString()), mustUUID(t, uuid.NewString())},
		"also_assigned_by": mustUUID(t, assigner),
		"open_only":        true,
		"without_lead":     false,
		"page_size":        51,
	})
	// the OR arm keeps an index only under a custom plan: a generic plan cannot simplify "self_assignees IS NULL"
	// away, so the whole arm is TRUE and the company's ordered index answers instead
	tx, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx, tx, tid)
	plan, err := st.Plan(ctx, tx, args...)
	require.NoError(t, tx.Rollback(ctx))
	require.NoError(t, err)
	require.Contains(t, plan, "idx_tasks_work_items_tenant_assigned_by", "the assigned-by arm does not use its index:\n%s", plan)
}

func mustUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	require.NoError(t, u.Scan(s))
	return u
}
