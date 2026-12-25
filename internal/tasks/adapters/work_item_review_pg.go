// work_item_review_pg.go holds the reads of review and reminders: the to_review box, the counts other
// modules ask for and the reminder scan. Company reads bind the tenant as
// [pg.TxScopeTenant] does; only the reminder scan is platform-wide.
package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// listReviewQueue is the to_review box: what waits on filter.Reviewer, oldest due first.
func (r *WorkItemRepository) listReviewQueue(
	ctx context.Context, tenantID tenancy.ID, f workitem.ListFilter, cursor pagination.Cursor, pageSize int,
) (pagination.Page[*workitem.WorkItem], error) {
	var none pagination.Page[*workitem.WorkItem]
	base, empty, err := walkBase(tenantID, f, cursor)
	if err != nil {
		return none, fmt.Errorf("tasks repo: %w", err)
	}
	binding := pagination.BindTenant(pagination.ListTasksWorkItems, tenantID)
	cursorOf := func(w *workitem.WorkItem) pagination.Cursor {
		return pagination.Cursor{Key: orderByDue, SortValue: w.DueAt(), ID: w.ID().String()}
	}
	if empty || !base.Reviewer.Valid {
		return pagination.BuildWalkPage([]*workitem.WorkItem{}, pageSize, nil, binding, cursorOf)
	}
	params := db.ListReviewQueueParams{
		TenantID: base.WalkTenant, Reviewer: base.Reviewer, Types: base.Types, Priorities: base.Priorities,
		Assignees: base.Assignees, BatchID: base.BatchID, LeadID: pgUUIDOpt(f.LeadID),
		DueBefore: pgconv.PgTimestamp(f.DueBefore), DueAfter: pgconv.PgTimestamp(f.DueAfter),
		DueFrom: pgconv.PgTimestamp(f.DueFrom), DueTo: pgconv.PgTimestamp(f.DueTo),
		CursorDueAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: pgUUIDOpt(cursor.ID),
		PageSize: int32(pageSize) + 1, //nolint:gosec // clamped ≤ 200
	}
	var items []*workitem.WorkItem
	err = r.tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListReviewQueue(ctx, params)
		if err != nil {
			return err
		}
		items = make([]*workitem.WorkItem, len(rows))
		for i, row := range rows {
			if items[i], err = snapshotFromColumns(workItemColumns(row)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return none, fmt.Errorf("tasks repo: review queue: %w", err)
	}
	return pagination.BuildWalkPage(items, pageSize, nil, binding, cursorOf)
}

// CountToReview counts what waits on the reviewer.
func (r *WorkItemRepository) CountToReview(ctx context.Context, tenantID tenancy.ID, reviewer string) (int64, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("tasks repo: %w", err)
	}
	rid, err := pgconv.ParseUUID("reviewer id", reviewer)
	if err != nil {
		return 0, fmt.Errorf("tasks repo: %w", err)
	}
	var n int64
	err = r.tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, err = r.q.WithTx(tx).CountToReview(ctx, db.CountToReviewParams{TenantID: tid, Reviewer: rid})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("tasks repo: count to review: %w", err)
	}
	return n, nil
}

// CountsByAssignee counts the open work of each member; a member holding none is absent.
func (r *WorkItemRepository) CountsByAssignee(ctx context.Context, tenantID tenancy.ID, members []string) (map[string]workitem.MemberCounts, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("tasks repo: %w", err)
	}
	out := map[string]workitem.MemberCounts{}
	err = r.tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).CountsByAssignee(ctx, db.CountsByAssigneeParams{TenantID: tid, Members: uuidArray(members)})
		if err != nil {
			return err
		}
		for _, row := range rows {
			out[uuidStringOrEmpty(row.AssignedToMembershipID)] = workitem.MemberCounts{Open: row.OpenTasks, Overdue: row.OverdueTasks, InReview: row.InReviewTasks}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tasks repo: counts by assignee: %w", err)
	}
	return out, nil
}

// ListDueSoon returns work whose reminder is due at asOf and not yet sent, in every company.
func (r *WorkItemRepository) ListDueSoon(ctx context.Context, asOf time.Time, limit int) ([]*workitem.WorkItem, error) {
	var out []*workitem.WorkItem
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListDueSoon(ctx, db.ListDueSoonParams{
			AsOf: pgconv.PgRequiredTimestamp(asOf),
			Lim:  int32(limit), //nolint:gosec // batch size
		})
		if err != nil {
			return err
		}
		out = make([]*workitem.WorkItem, len(rows))
		for i, row := range rows {
			if out[i], err = snapshotFromColumns(workItemColumns(row)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tasks repo: list due soon: %w", err)
	}
	return out, nil
}
