package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// recordReminderMove appends the history row of one reminder move, inside the transaction that
// moves the reminder (the repository calls it while draining the aggregate's events), so the move
// and its trail commit or roll back together (ADR 0076 W7).
func recordReminderMove(ctx context.Context, tx pgx.Tx, e reminder.ReassignedEvent) error {
	tid, err := uuid.Parse(e.TenantID.String())
	if err != nil {
		return fmt.Errorf("crm reminder history: parse tenant id %q: %w", e.TenantID, err)
	}
	rid, err := uuid.Parse(e.ReminderID.String())
	if err != nil {
		return fmt.Errorf("crm reminder history: parse reminder id %q: %w", e.ReminderID, err)
	}
	lid, err := uuid.Parse(e.LeadID.String())
	if err != nil {
		return fmt.Errorf("crm reminder history: parse lead id %q: %w", e.LeadID, err)
	}
	return db.New(tx).InsertReminderAssignment(ctx, db.InsertReminderAssignmentParams{
		ID:                           pgconv.PgUUID(ids.NewV7()),
		TenantID:                     pgconv.PgUUID(tid),
		ReminderID:                   pgconv.PgUUID(rid),
		LeadID:                       pgconv.PgUUID(lid),
		PreviousAssigneeMembershipID: uuidParamOpt(e.PreviousAssignee),
		AssigneeMembershipID:         uuidParamOpt(e.NewAssignee),
		AssignedByMembershipID:       uuidParamOpt(e.ReassignedByMembershipID),
		ActOperatorID:                uuidParamOpt(e.ActOperatorID),
		Reason:                       e.Reason,
		BatchID:                      uuidParamOpt(e.BatchID),
		AssignedAt:                   pgconv.PgRequiredTimestamp(e.At),
	})
}

// ReminderAssignmentHistoryPG is the pgx/sqlc-backed [reminder.AssignmentLister]. Reads run in a
// tenant-scoped transaction (pg.TxScopeTenant), so RLS binds the rows.
type ReminderAssignmentHistoryPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReminderAssignmentHistoryPG wires the reader.
func NewReminderAssignmentHistoryPG(pool *pgxpool.Pool, tx *pg.Transactor) *ReminderAssignmentHistoryPG {
	return &ReminderAssignmentHistoryPG{tx: tx, q: db.New(pool)}
}

var _ reminder.AssignmentLister = (*ReminderAssignmentHistoryPG)(nil)

// ListByLead satisfies [reminder.AssignmentLister]: newest first, keyset on (assigned_at, id).
func (h *ReminderAssignmentHistoryPG) ListByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[reminder.Assignment], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[reminder.Assignment]{}, fmt.Errorf("crm reminder history: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return pagination.Page[reminder.Assignment]{}, fmt.Errorf("crm reminder history: %w", err)
	}
	return pg.KeysetPage(ctx, h.tx, tenancy.ID(tenantID), pageSize, pagination.ListCrmReminderAssignments,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.ListReminderAssignmentsByLeadRow, error) {
			return h.q.WithTx(tx).ListReminderAssignmentsByLead(ctx, db.ListReminderAssignmentsByLeadParams{
				TenantID: tid, LeadID: lid,
				CursorAssignedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		func(r db.ListReminderAssignmentsByLeadRow) reminder.Assignment {
			return reminder.Assignment{
				ID:               uuidStringOrEmpty(r.ID),
				ReminderID:       reminder.ID(uuidStringOrEmpty(r.ReminderID)),
				LeadID:           crmlead.ID(uuidStringOrEmpty(r.LeadID)),
				PreviousAssignee: uuidStringOrEmpty(r.PreviousAssigneeMembershipID),
				Assignee:         uuidStringOrEmpty(r.AssigneeMembershipID),
				AssignedBy:       uuidStringOrEmpty(r.AssignedByMembershipID),
				BySupport:        r.ActOperatorID.Valid,
				Reason:           r.Reason,
				BatchID:          uuidStringOrEmpty(r.BatchID),
				At:               r.AssignedAt.Time.UTC(),
			}
		},
		func(a reminder.Assignment) pagination.Cursor { return pagination.Cursor{SortValue: a.At, ID: a.ID} })
}
