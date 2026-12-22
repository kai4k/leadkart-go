package crmtest

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// LeadAssignee reads a lead's current assignee through the shipped GetCrmLeadAssignee.
func LeadAssignee(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, leadID string) string {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	lid, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	var out string
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		a, err := q.GetCrmLeadAssignee(ctx, db.GetCrmLeadAssigneeParams{TenantID: tid, LeadID: lid})
		out = pgconv.UUIDFromPg(a).String()
		return err
	})
	return out
}

// LeadAssignmentHistory lists a lead's assignment history (one big page) through
// the shipped ListAssignmentHistoryPageByLead.
func LeadAssignmentHistory(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, leadID string) []db.CrmAssignmentHistory {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	lid, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	var out []db.CrmAssignmentHistory
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		var err error
		out, err = q.ListAssignmentHistoryPageByLead(ctx, db.ListAssignmentHistoryPageByLeadParams{TenantID: tid, LeadID: lid, PageSize: 1000})
		return err
	})
	return out
}

// LeadReminderHistory lists a lead's reminder moves (one big page) through the
// shipped ListReminderAssignmentsByLead.
func LeadReminderHistory(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, leadID string) []db.ListReminderAssignmentsByLeadRow {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	lid, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	var out []db.ListReminderAssignmentsByLeadRow
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		var err error
		out, err = q.ListReminderAssignmentsByLead(ctx, db.ListReminderAssignmentsByLeadParams{TenantID: tid, LeadID: lid, PageSize: 1000})
		return err
	})
	return out
}

// LeadCallLogs lists a lead's call logs (one big page) through the shipped
// ListCallLogsPageByLead.
func LeadCallLogs(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenant.ID, leadID string) []db.CrmCallLog {
	t.Helper()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	lid, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	var out []db.CrmCallLog
	InTenant(ctx, t, pool, tenantID, func(ctx context.Context, q *db.Queries) error {
		var err error
		out, err = q.ListCallLogsPageByLead(ctx, db.ListCallLogsPageByLeadParams{TenantID: tid, LeadID: lid, PageSize: 1000})
		return err
	})
	return out
}
