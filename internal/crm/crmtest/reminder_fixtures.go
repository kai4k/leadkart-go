package crmtest

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// InTenant runs fn with the shipped CRM queries inside a tenant-scoped (RLS)
// transaction, committing on success. Tests use it to read or seed rows through
// generated queries instead of writing SQL.
func InTenant(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries) error) {
	t.Helper()
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, db.New(tx))
	}))
}

// SeedPendingReminder inserts a pending manual reminder assigned to (and created
// by) one member, through the shipped InsertReminder. notes may be empty;
// notified nil leaves the due notice armed.
func SeedPendingReminder(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, id, leadID, membershipID string, due time.Time, notes string, notified *time.Time, createdAt time.Time) {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	rid, err := pgconv.ParseUUID("reminder id", id)
	require.NoError(t, err)
	lid, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	mid, err := pgconv.ParseUUID("membership id", membershipID)
	require.NoError(t, err)
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		return q.InsertReminder(ctx, db.InsertReminderParams{
			ID: rid, TenantID: tid, LeadID: lid,
			AssignedToMembershipID: mid, CreatedByMembershipID: mid,
			Type: "manual", State: "pending",
			DueAt: pgconv.PgRequiredTimestamp(due), Notes: notes,
			DueNotifiedAt: pgconv.PgTimestampPtr(notified),
			CreatedAt:     pgconv.PgRequiredTimestamp(createdAt),
		})
	})
}

// Reminder reads one reminder through the shipped GetReminderByID.
func Reminder(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, id string) db.CrmReminder {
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
