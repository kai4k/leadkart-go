package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// optUUID parses an optional uuid string: "" or malformed is NULL.
func optUUID(s string) pgtype.UUID {
	parsed, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgconv.PgUUID(parsed)
}

// recordReassignment appends the history row of one reassignment, inside the transaction that
// moves the task (the repository calls it while draining the aggregate's events), so the move
// and its trail commit or roll back together (ADR 0076 A1).
func recordReassignment(ctx context.Context, tx pgx.Tx, e workitem.ReassignedEvent) error {
	tid, err := uuid.Parse(e.TenantID.String())
	if err != nil {
		return fmt.Errorf("tasks history: parse tenant id %q: %w", e.TenantID, err)
	}
	wid, err := uuid.Parse(e.WorkItemID.String())
	if err != nil {
		return fmt.Errorf("tasks history: parse work item id %q: %w", e.WorkItemID, err)
	}
	return db.New(tx).InsertWorkItemAssignment(ctx, db.InsertWorkItemAssignmentParams{
		ID:                     pgconv.PgUUID(ids.NewV7()),
		TenantID:               pgconv.PgUUID(tid),
		WorkItemID:             pgconv.PgUUID(wid),
		PreviousAssignee:       optUUID(e.PreviousAssignee),
		AssigneeMembershipID:   optUUID(e.NewAssigneeMembershipID),
		AssignedByMembershipID: optUUID(e.ReassignedByMembershipID),
		Reason:                 e.Reason,
		BatchID:                optUUID(e.BatchID),
		AssignedAt:             pgconv.PgRequiredTimestamp(e.At),
	})
}

// AssignmentHistoryPG is the pgx/sqlc-backed [workitem.AssignmentLister]. Reads run in a
// tenant-scoped transaction (pg.TxScopeTenant).
type AssignmentHistoryPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewAssignmentHistoryPG wires the reader.
func NewAssignmentHistoryPG(pool *pgxpool.Pool, tx *pg.Transactor) *AssignmentHistoryPG {
	return &AssignmentHistoryPG{tx: tx, q: db.New(pool)}
}

var _ workitem.AssignmentLister = (*AssignmentHistoryPG)(nil)

// ListByWorkItem satisfies [workitem.AssignmentLister]: newest first, keyset on (assigned_at, id).
func (h *AssignmentHistoryPG) ListByWorkItem(ctx context.Context, tenantID tenant.ID, id workitem.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[workitem.Assignment], error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[workitem.Assignment]{}, fmt.Errorf("tasks history: parse tenant id %q: %w", tenantID, err)
	}
	wid, err := uuid.Parse(id.String())
	if err != nil {
		return pagination.Page[workitem.Assignment]{}, fmt.Errorf("tasks history: parse work item id %q: %w", id, err)
	}
	clamped := pagination.ClampPageSize(pageSize)
	params := db.ListWorkItemAssignmentsParams{
		TenantID:         pgconv.PgUUID(tid),
		WorkItemID:       pgconv.PgUUID(wid),
		CursorAssignedAt: pgconv.PgTimestamp(cursor.SortValue),
		CursorID:         optUUID(cursor.ID),
		PageSize:         int32(clamped) + 1, //nolint:gosec // clamped ≤ 200 by ClampPageSize
	}
	var rows []db.ListWorkItemAssignmentsRow
	err = h.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		got, qerr := h.q.WithTx(tx).ListWorkItemAssignments(ctx, params)
		if qerr != nil {
			return fmt.Errorf("tasks history: list: %w", qerr)
		}
		rows = got
		return nil
	})
	if err != nil {
		return pagination.Page[workitem.Assignment]{}, err
	}
	items := make([]workitem.Assignment, 0, len(rows))
	for _, r := range rows {
		items = append(items, workitem.Assignment{
			ID:               uuidStringOrEmpty(r.ID),
			WorkItemID:       workitem.ID(uuidStringOrEmpty(r.WorkItemID)),
			PreviousAssignee: uuidStringOrEmpty(r.PreviousAssigneeMembershipID),
			Assignee:         uuidStringOrEmpty(r.AssigneeMembershipID),
			AssignedBy:       uuidStringOrEmpty(r.AssignedByMembershipID),
			Reason:           r.Reason,
			BatchID:          uuidStringOrEmpty(r.BatchID),
			At:               r.AssignedAt.Time.UTC(),
		})
	}
	return pagination.BuildPage(items, clamped, func(a workitem.Assignment) pagination.Cursor {
		return pagination.Cursor{SortValue: a.At, ID: a.ID}
	}), nil
}

// LeadOwnershipPG is the pgx/sqlc-backed [workitem.LeadOwnerTracker]: the per-lead watermark table.
// Every method runs in a tenant-scoped transaction (pg.TxScopeTenant), so RLS binds the rows.
type LeadOwnershipPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadOwnershipPG wires the watermark.
func NewLeadOwnershipPG(pool *pgxpool.Pool, tx *pg.Transactor) *LeadOwnershipPG {
	return &LeadOwnershipPG{tx: tx, q: db.New(pool)}
}

var _ workitem.LeadOwnerTracker = (*LeadOwnershipPG)(nil)

// Advance satisfies [workitem.LeadOwnerTracker]: one upsert that only a newer assignment wins, then the
// holder of record.
func (o *LeadOwnershipPG) Advance(ctx context.Context, tenantID tenant.ID, leadID, assignee string, at time.Time) (string, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return "", fmt.Errorf("tasks lead owner: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(leadID)
	if err != nil {
		return "", fmt.Errorf("tasks lead owner: parse lead id %q: %w", leadID, err)
	}
	who, err := uuid.Parse(assignee)
	if err != nil {
		return "", fmt.Errorf("tasks lead owner: parse assignee %q: %w", assignee, err)
	}
	var current string
	err = o.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := o.q.WithTx(tx)
		got, qerr := q.AdvanceLeadOwner(ctx, db.AdvanceLeadOwnerParams{
			TenantID: pgconv.PgUUID(tid), LeadID: pgconv.PgUUID(lid),
			AssigneeMembershipID: pgconv.PgUUID(who), AssignedAt: pgconv.PgRequiredTimestamp(at),
		})
		if qerr != nil {
			return fmt.Errorf("tasks lead owner: advance: %w", qerr)
		}
		current = uuidStringOrEmpty(got)
		return nil
	})
	return current, err
}
