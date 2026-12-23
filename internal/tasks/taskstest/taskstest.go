// Package taskstest holds Tasks fixtures and reads for tests in other packages.
//
// Like the other *test packages it goes through the shipped sqlc queries inside a
// tenant-scoped transaction, so a test never writes SQL.
package taskstest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
)

// InTenant runs fn with the shipped Tasks queries inside a tenant-scoped (RLS)
// transaction, committing on success.
func InTenant(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, fn func(ctx context.Context, q *db.Queries) error) {
	t.Helper()
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	}))
}

func uid(t testing.TB, what, s string) pgtype.UUID {
	t.Helper()
	u, err := pgconv.ParseUUID(what, s)
	require.NoError(t, err)
	return u
}

// SeedPendingFollowUp inserts a pending medium-priority "Call" follow-up due in a
// day, held by holder and assigned by assigner (also its creator), optionally on a
// lead, through the shipped InsertWorkItem.
func SeedPendingFollowUp(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, id, holder, assigner string, leadID *string) {
	t.Helper()
	now := time.Now()
	lead := pgtype.UUID{}
	if leadID != nil {
		lead = uid(t, "lead id", *leadID)
	}
	by := uid(t, "assigner id", assigner)
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		return q.InsertWorkItem(ctx, db.InsertWorkItemParams{
			ID: uid(t, "work item id", id), TenantID: uid(t, "tenant id", tenantID.String()),
			Type: "follow_up", Priority: "medium", State: "pending", Title: "Call",
			AssignedToMembershipID: uid(t, "holder id", holder), AssignedByMembershipID: by,
			DueAt:     pgconv.PgRequiredTimestamp(now.Add(24 * time.Hour)),
			CreatedAt: pgconv.PgRequiredTimestamp(now), CreatedByMembershipID: by,
			LeadID: lead,
		})
	})
}

// WorkItem reads one work item through the shipped GetWorkItemByID.
func WorkItem(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, id string) db.GetWorkItemByIDRow {
	t.Helper()
	var out db.GetWorkItemByIDRow
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		var err error
		out, err = q.GetWorkItemByID(ctx, db.GetWorkItemByIDParams{TenantID: uid(t, "tenant id", tenantID.String()), ID: uid(t, "work item id", id)})
		return err
	})
	return out
}

// LeadWorkItemCount counts the live work items raised for one lead, through the
// shipped ListLeadWorkItemsPage (one big page).
func LeadWorkItemCount(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, leadID string) int {
	t.Helper()
	var n int
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, err := q.ListLeadWorkItemsPage(ctx, db.ListLeadWorkItemsPageParams{
			TenantID: uid(t, "tenant id", tenantID.String()), LeadID: uid(t, "lead id", leadID), PageSize: 1000,
		})
		n = len(rows)
		return err
	})
	return n
}

// SeedLeadOwner records a lead's owner of record at assignment version 0, through
// the shipped AdvanceLeadOwner.
func SeedLeadOwner(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, leadID, owner string) {
	t.Helper()
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		_, err := q.AdvanceLeadOwner(ctx, db.AdvanceLeadOwnerParams{
			TenantID: uid(t, "tenant id", tenantID.String()), LeadID: uid(t, "lead id", leadID),
			AssigneeMembershipID: uid(t, "owner id", owner),
		})
		return err
	})
}

// WorkItemHistory lists a task's reassignment history rows (newest first, one big
// page) through the shipped ListWorkItemAssignments.
func WorkItemHistory(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, workItemID string) []db.ListWorkItemAssignmentsRow {
	t.Helper()
	var out []db.ListWorkItemAssignmentsRow
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		var err error
		out, err = q.ListWorkItemAssignments(ctx, db.ListWorkItemAssignmentsParams{
			TenantID: uid(t, "tenant id", tenantID.String()), WorkItemID: uid(t, "work item id", workItemID), PageSize: 1000,
		})
		return err
	})
	return out
}
