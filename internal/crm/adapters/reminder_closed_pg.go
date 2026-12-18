package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var _ reminder.ClosedLister = (*ReminderRepository)(nil)

// ListClosedByLead satisfies [reminder.ClosedLister]: a lead's sent and cancelled reminders, newest
// closed first, keyset on (closed instant, id), served by idx_crm_reminders_tenant_lead_closed.
func (r *ReminderRepository) ListClosedByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*reminder.Reminder], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, fmt.Errorf("crm reminder repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, fmt.Errorf("crm reminder repo: %w", err)
	}
	// the page is built over raw rows (the cursor needs only their closed instant and id) and the rows
	// are hydrated afterwards, so a corrupt row is an error, not a skipped item
	rows, err := pg.KeysetPage(ctx, r.tx, tenancy.ID(tenantID), pageSize, pagination.ListCrmClosedReminders,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.CrmReminder, error) {
			return r.q.WithTx(tx).ListClosedRemindersPageByLead(ctx, db.ListClosedRemindersPageByLeadParams{
				TenantID: tid, LeadID: lid,
				CursorClosedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		func(row db.CrmReminder) db.CrmReminder { return row },
		func(row db.CrmReminder) pagination.Cursor {
			closed := row.SentAt
			if !closed.Valid {
				closed = row.CancelledAt
			}
			return pagination.Cursor{SortValue: pgconv.TimeFromPg(closed), ID: pgconv.UUIDFromPg(row.ID).String()}
		})
	if err != nil {
		return pagination.Page[*reminder.Reminder]{}, fmt.Errorf("crm reminder repo: list closed: %w", err)
	}
	items := make([]*reminder.Reminder, 0, len(rows.Items))
	for _, row := range rows.Items {
		hydrated, herr := rowToReminder(row)
		if herr != nil {
			return pagination.Page[*reminder.Reminder]{}, herr
		}
		items = append(items, hydrated)
	}
	return pagination.Page[*reminder.Reminder]{Items: items, HasMore: rows.HasMore, NextCursor: rows.NextCursor}, nil
}
