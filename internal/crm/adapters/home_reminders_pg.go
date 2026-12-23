// home_reminders_pg.go — the CRM side of the Home's follow-ups and next visit (web contract
// A-1): the caller's own pending reminders, as the Home's ReminderReader port. Three bounded
// statements over the assignee's open reminders (idx_crm_reminders_pending_assignee_due), in
// one tenant transaction (RLS binds as well as the tenant_id predicate).

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// Agenda satisfies the Home's ReminderReader port.
//
// It plans custom (JoinTxPgxTenantCustomPlans): the three statements are served by the caller's own
// index, and a generic plan prices a bound company at the average one (about three reminders beside a
// long tail of small companies), where the company-wide index ties the caller's and, read in due order,
// walks every member's pending reminders to find the caller's (measured: 2,680 rows for a count of 67).
func (h *HomeFacts) Agenda(ctx context.Context, tenantID tenancy.ID, membershipID string, now, dayEnd, cutoff time.Time, rows int) (homefacts.Agenda, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return homefacts.Agenda{}, fmt.Errorf("crm home: parse tenant id: %w", err)
	}
	who, err := uuid.Parse(membershipID)
	if err != nil {
		return homefacts.Agenda{}, fmt.Errorf("crm home: parse membership id: %w", err)
	}
	pgTenant, pgWho := pgconv.PgUUID(tid), pgconv.PgUUID(who)
	end := pgconv.PgRequiredTimestamp(dayEnd)
	var out homefacts.Agenda
	err = h.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		c, qerr := q.HomeReminderCounts(ctx, db.HomeReminderCountsParams{
			TenantID: pgTenant, Assignee: pgWho, DayEnd: end, Cutoff: pgconv.PgRequiredTimestamp(cutoff),
		})
		if qerr != nil {
			return fmt.Errorf("crm home: reminder counts: %w", qerr)
		}
		out.DueToday, out.OverdueOver24h = c.DueToday, c.OverdueOver24h
		if rows > 0 && c.DueToday > 0 {
			//nolint:gosec // rows is a small constant chosen by the Home
			list, qerr := q.HomeReminderRows(ctx, db.HomeReminderRowsParams{TenantID: pgTenant, Assignee: pgWho, DayEnd: end, RowLimit: int32(rows)})
			if qerr != nil {
				return fmt.Errorf("crm home: reminder rows: %w", qerr)
			}
			for _, row := range list {
				out.Rows = append(out.Rows, reminderOf(row))
			}
		}
		next, qerr := q.HomeNextReminder(ctx, db.HomeNextReminderParams{TenantID: pgTenant, Assignee: pgWho, Now: pgconv.PgRequiredTimestamp(now), DayEnd: end})
		if qerr != nil {
			return fmt.Errorf("crm home: next reminder: %w", qerr)
		}
		if len(next) > 0 { // at most one row: none left today is a normal answer
			r := reminderOf(db.HomeReminderRowsRow(next[0]))
			out.Next = &r
		}
		return nil
	})
	return out, err
}

func reminderOf(r db.HomeReminderRowsRow) homefacts.Reminder {
	area := r.District
	if area == "" {
		area = r.City
	}
	return homefacts.Reminder{
		ID: uuid.UUID(r.ID.Bytes).String(), LeadID: uuid.UUID(r.LeadID.Bytes).String(), LeadName: r.ContactName,
		Area: area, City: r.City, Stage: r.Stage, Temperature: r.Temperature, Note: r.Notes, DueAt: pgconv.TimeFromPg(r.DueAt),
	}
}
