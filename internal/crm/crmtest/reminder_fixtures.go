package crmtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// InTenant runs fn with the shipped CRM queries inside a tenant-scoped (RLS)
// transaction, committing on success. Tests use it to read or seed rows through
// generated queries instead of writing SQL.
func InTenant(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, fn func(ctx context.Context, q *db.Queries) error) {
	t.Helper()
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	}))
}

// SeedPendingReminder inserts a pending manual reminder assigned to (and created
// by) one member (use [SeedPendingReminderBy] for a distinct creator), through the shipped InsertReminder. notes may be empty;
// notified nil leaves the due notice armed.
func SeedPendingReminder(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, id, leadID, membershipID string, due time.Time, notes string, notified *time.Time, createdAt time.Time) {
	t.Helper()
	SeedPendingReminderBy(ctx, t, pool, tenantID, id, leadID, membershipID, membershipID, due, notes, notified, createdAt)
}

// SeedPendingReminderBy is [SeedPendingReminder] with a creator apart from the assignee, so a test
// can tell "created by" from "assigned to" (a reminder set for someone else, a hand-over).
func SeedPendingReminderBy(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, id, leadID, assigneeID, creatorID string, due time.Time, notes string, notified *time.Time, createdAt time.Time) {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	rid, err := pgconv.ParseUUID("reminder id", id)
	require.NoError(t, err)
	lid, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	mid, err := pgconv.ParseUUID("assignee id", assigneeID)
	require.NoError(t, err)
	cid, err := pgconv.ParseUUID("creator id", creatorID)
	require.NoError(t, err)
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		return q.InsertReminder(ctx, db.InsertReminderParams{
			ID: rid, TenantID: tid, LeadID: lid,
			AssignedToMembershipID: mid, CreatedByMembershipID: cid,
			Type: "manual", State: "pending",
			DueAt: pgconv.PgRequiredTimestamp(due), Notes: notes,
			DueNotifiedAt: pgconv.PgTimestampPtr(notified),
			CreatedAt:     pgconv.PgRequiredTimestamp(createdAt),
		})
	})
}

// Reminder reads one reminder through the shipped GetReminderByID.
func Reminder(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, id string) db.CrmReminder {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	rid, err := pgconv.ParseUUID("reminder id", id)
	require.NoError(t, err)
	var out db.CrmReminder
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		var err error
		out, err = q.GetReminderByID(ctx, db.GetReminderByIDParams{TenantID: tid, ID: rid})
		return err
	})
	return out
}
