package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

//go:generate go run ./worksqlgen/gen

// WorkItemRepository is the pgx/sqlc-backed implementation of
// [workitem.Repository]. Tenant-scoped — every read/write runs under
// [pg.TxScopeTenant] so the connection's `app.tenant_id` GUC binds
// before queries touch the table; Postgres RLS does the rest.
type WorkItemRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewWorkItemRepository wires the repository against pool + transactor.
func NewWorkItemRepository(pool *pgxpool.Pool, tx *pg.Transactor) *WorkItemRepository {
	return &WorkItemRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [workitem.Repository]. Joins a surrounding UnitOfWork
// tx when ctx carries one (per ADR 0047); otherwise opens its own tx
// under tenant scope bound from the aggregate's TenantID.
//
// Translates the partial-unique-index 23505 SQLSTATE to
// [workitem.ErrAlreadyExistsForSource] so subscriber idempotency
// surfaces cleanly.
func (r *WorkItemRepository) Add(ctx context.Context, w *workitem.WorkItem) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, w)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(w.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, w)
	})
}

func (r *WorkItemRepository) addOnTx(ctx context.Context, tx pgx.Tx, w *workitem.WorkItem) error {
	q := r.q.WithTx(tx)
	if err := insertWorkItemRow(ctx, q, w); err != nil {
		return err
	}
	return drainWorkItemEvents(ctx, tx, w)
}

// UpdateByID satisfies [workitem.Repository] — TDL Sep 2024 UpdateFn
// pattern. Load → updateFn → persist (if shouldPersist) → drain events.
func (r *WorkItemRepository) UpdateByID(
	ctx context.Context,
	tenantID tenancy.ID,
	id workitem.ID,
	updateFn func(*workitem.WorkItem) (bool, error),
) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tenantID, id, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, id, updateFn)
	})
}

func (r *WorkItemRepository) updateOnTx(
	ctx context.Context,
	tx pgx.Tx,
	tenantID tenancy.ID,
	id workitem.ID,
	updateFn func(*workitem.WorkItem) (bool, error),
) error {
	q := r.q.WithTx(tx)
	w, err := loadWorkItemForUpdate(ctx, q, tenantID, id)
	if err != nil {
		return err
	}
	persist, err := updateFn(w)
	if err != nil {
		return err
	}
	if !persist {
		_ = w.PullEvents()
		return nil
	}
	if err := persistWorkItemState(ctx, q, w); err != nil {
		return err
	}
	return drainWorkItemEvents(ctx, tx, w)
}

// GetByID satisfies [workitem.Repository]. Tenant-scoped read.
func (r *WorkItemRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id workitem.ID) (*workitem.WorkItem, error) {
	var out *workitem.WorkItem
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		got, err := loadWorkItem(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetOpenBySource satisfies [workitem.Repository] — subscriber-flow
// idempotency lookup.
func (r *WorkItemRepository) GetOpenBySource(ctx context.Context, tenantID tenancy.ID, entityType, entityID string) (*workitem.WorkItem, error) {
	if entityType == "" || entityID == "" {
		return nil, workitem.ErrNotFound
	}
	var out *workitem.WorkItem
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetOpenWorkItemBySource(ctx, db.GetOpenWorkItemBySourceParams{
			SourceEntityType: pgconv.ZeroToNil(entityType),
			SourceEntityID:   pgconv.ZeroToNil(entityID),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return workitem.ErrNotFound
			}
			return fmt.Errorf("tasks repo: get open by source: %w", err)
		}
		hydrated, hErr := openBySourceRowToWorkItem(row)
		if hErr != nil {
			return hErr
		}
		out = hydrated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPage satisfies [workitem.Repository] — cursor-paginated list.
func (r *WorkItemRepository) ListPage(
	ctx context.Context,
	tenantID tenancy.ID,
	filter workitem.ListFilter,
	cursor pagination.Cursor,
	pageSize int,
) (pagination.Page[*workitem.WorkItem], error) {
	if filter.ToReview {
		return r.listReviewQueue(ctx, tenantID, filter, cursor, pagination.ClampPageSize(pageSize))
	}
	if filter.Order != "" {
		return r.listSorted(ctx, tenantID, filter, cursor, pagination.ClampPageSize(pageSize))
	}
	clamped := pagination.ClampPageSize(pageSize)
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*workitem.WorkItem]{}, fmt.Errorf("tasks repo: parse tenant id %q: %w", tenantID, err)
	}

	params := db.ListWorkItemsPageParams{
		TenantID:       pgconv.PgUUID(tid),
		PageSize:       int32(clamped) + 1, //nolint:gosec // clamped ≤ 200
		State:          pgconv.ZeroToNil(filter.State.String()),
		Type:           pgconv.ZeroToNil(filter.Type.String()),
		Priority:       pgconv.ZeroToNil(filter.Priority.String()),
		Assignee:       pgUUIDOpt(filter.AssignedToMembershipID),
		SelfAssignees:  uuidArrayOpt(filter.SelfFilter),
		AlsoAssignedBy: pgUUIDOpt(filter.AlsoAssignedBy),
		BatchID:        pgUUIDOpt(filter.BatchID),
		OpenOnly:       filter.OpenOnly,
		WithoutLead:    filter.WithoutLead,
		DueBefore:      pgconv.PgTimestamp(filter.DueBefore),
		DueAfter:       pgconv.PgTimestamp(filter.DueAfter),
		CursorDueAt:    pgconv.PgTimestamp(cursor.SortValue),
		CursorID:       pgUUIDOpt(cursor.ID),
	}
	read := func(ctx context.Context, q *db.Queries) ([]db.ListWorkItemsPageRow, error) {
		return q.ListWorkItemsPage(ctx, params)
	}
	if filter.LeadID != "" {
		// a lead's tasks have a statement of their own, so the lead predicate keeps its index under a
		// generic plan; its row type is the same columns, converted field for field
		lead, perr := pgconv.ParseUUID("lead id", filter.LeadID)
		if perr != nil {
			return pagination.Page[*workitem.WorkItem]{}, fmt.Errorf("tasks repo: %w", perr)
		}
		leadParams := db.ListLeadWorkItemsPageParams{
			TenantID: params.TenantID, LeadID: lead, PageSize: params.PageSize, State: params.State, Type: params.Type,
			Priority: params.Priority, Assignee: params.Assignee, SelfAssignees: params.SelfAssignees,
			AlsoAssignedBy: params.AlsoAssignedBy, BatchID: params.BatchID, OpenOnly: params.OpenOnly,
			DueBefore: params.DueBefore, DueAfter: params.DueAfter, CursorDueAt: params.CursorDueAt, CursorID: params.CursorID,
		}
		read = func(ctx context.Context, q *db.Queries) ([]db.ListWorkItemsPageRow, error) {
			got, err := q.ListLeadWorkItemsPage(ctx, leadParams)
			rows := make([]db.ListWorkItemsPageRow, len(got))
			for i, row := range got {
				rows[i] = db.ListWorkItemsPageRow(row)
			}
			return rows, err
		}
	}

	var rows []db.ListWorkItemsPageRow
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, err := read(ctx, r.q.WithTx(tx))
		if err != nil {
			return fmt.Errorf("tasks repo: list page: %w", err)
		}
		rows = got
		return nil
	})
	if err != nil {
		return pagination.Page[*workitem.WorkItem]{}, err
	}

	hasMore := false
	if len(rows) > clamped {
		hasMore = true
		rows = rows[:clamped]
	}
	items := make([]*workitem.WorkItem, 0, len(rows))
	for _, row := range rows {
		hydrated, hErr := listRowToWorkItem(row)
		if hErr != nil {
			return pagination.Page[*workitem.WorkItem]{}, hErr
		}
		items = append(items, hydrated)
	}
	next := ""
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		token, err := pagination.Encode(pagination.Cursor{SortValue: last.DueAt(), ID: last.ID().String()}, pagination.BindTenant(pagination.ListTasksWorkItems, tenantID))
		if err != nil {
			return pagination.Page[*workitem.WorkItem]{}, err
		}
		next = token
	}
	return pagination.Page[*workitem.WorkItem]{
		Items:      items,
		HasMore:    hasMore,
		NextCursor: next,
	}, nil
}

// ListOverdueCandidates satisfies [workitem.Repository] — cross-tenant
// scan for the periodic overdue-scan job. Platform scope.
func (r *WorkItemRepository) ListOverdueCandidates(ctx context.Context, tenantID tenancy.ID, asOf time.Time, limit int) ([]*workitem.WorkItem, error) {
	if limit <= 0 {
		limit = 100
	}
	var tidParam pgtype.UUID
	if !tenantID.IsZero() {
		parsed, err := uuid.Parse(tenantID.String())
		if err != nil {
			return nil, fmt.Errorf("tasks repo: parse tenant id %q: %w", tenantID, err)
		}
		tidParam = pgconv.PgUUID(parsed)
	}
	var out []*workitem.WorkItem
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListOverdueCandidates(ctx, db.ListOverdueCandidatesParams{
			AsOf:     pgconv.PgRequiredTimestamp(asOf),
			TenantID: tidParam,
			RowLimit: int32(limit), //nolint:gosec // limit ≤ 100 typically
		})
		if err != nil {
			return fmt.Errorf("tasks repo: list overdue: %w", err)
		}
		out = make([]*workitem.WorkItem, 0, len(rows))
		for _, row := range rows {
			hydrated, hErr := overdueCandidateRowToWorkItem(row)
			if hErr != nil {
				return hErr
			}
			out = append(out, hydrated)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CountDashboard satisfies [workitem.Repository].
func (r *WorkItemRepository) CountDashboard(ctx context.Context, tenantID tenancy.ID, visibleMembershipIDs []string, alsoAssignedBy string, asOf time.Time) (workitem.DashboardCounts, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return workitem.DashboardCounts{}, fmt.Errorf("tasks repo: parse tenant id %q: %w", tenantID, err)
	}
	var visible []pgtype.UUID // nil = the whole company (SQL NULL); an empty non-nil slice = nobody
	if visibleMembershipIDs != nil {
		visible = make([]pgtype.UUID, 0, len(visibleMembershipIDs))
		for _, raw := range visibleMembershipIDs {
			parsed, err := uuid.Parse(raw)
			if err != nil {
				return workitem.DashboardCounts{}, fmt.Errorf("tasks repo: parse visible membership id %q: %w", raw, err)
			}
			visible = append(visible, pgconv.PgUUID(parsed))
		}
	}

	off := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
	dayStart := expiry.DayStart(expiry.BusinessDay(asOf, off), off)

	var out workitem.DashboardCounts
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.DashboardCounts(ctx, db.DashboardCountsParams{
			TenantID:             pgconv.PgUUID(tid),
			DayStart:             pgconv.PgRequiredTimestamp(dayStart),
			DayEnd:               pgconv.PgRequiredTimestamp(dayStart.AddDate(0, 0, 1)),
			VisibleMembershipIds: visible,
			AlsoAssignedBy:       pgUUIDOpt(alsoAssignedBy),
		})
		if err != nil {
			return fmt.Errorf("tasks repo: dashboard counts: %w", err)
		}
		out = workitem.DashboardCounts{
			Today:           int(row.Today),
			Upcoming:        int(row.Upcoming),
			Overdue:         int(row.Overdue),
			CompletedToday:  int(row.CompletedToday),
			TotalPending:    int(row.TotalPending),
			TotalInProgress: int(row.TotalInProgress),
		}
		return nil
	})
	if err != nil {
		return workitem.DashboardCounts{}, err
	}
	return out, nil
}

// CountOpenByState satisfies [workitem.Repository].
func (r *WorkItemRepository) CountOpenByState(ctx context.Context, tenantID tenancy.ID, assignee string) (workitem.OpenCounts, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return workitem.OpenCounts{}, fmt.Errorf("tasks repo: parse tenant id %q: %w", tenantID, err)
	}
	var out workitem.OpenCounts
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).CountOpenByAssignee(ctx, db.CountOpenByAssigneeParams{
			TenantID:               pgconv.PgUUID(tid),
			AssignedToMembershipID: pgUUIDOpt(assignee),
		})
		if err != nil {
			return fmt.Errorf("tasks repo: count open by assignee: %w", err)
		}
		for _, row := range rows {
			switch workitem.State(row.State) {
			case workitem.StatePending:
				out.Pending = int(row.N)
			case workitem.StateInProgress, workitem.StateInReview: // work in review is still the member's
				out.InProgress += int(row.N)
			case workitem.StateOverdue:
				out.Overdue = int(row.N)
			}
		}
		return nil
	})
	return out, err
}

// ----- Helpers --------------------------------------------------------------

func loadWorkItem(ctx context.Context, q *db.Queries, tenantID tenancy.ID, id workitem.ID) (*workitem.WorkItem, error) {
	tid, lid, err := parseTenantAndID(tenantID, id)
	if err != nil {
		return nil, err
	}
	row, err := q.GetWorkItemByID(ctx, db.GetWorkItemByIDParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(lid)})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, workitem.ErrNotFound
		}
		return nil, fmt.Errorf("tasks repo: get by id: %w", err)
	}
	return getByIDRowToWorkItem(row)
}

// loadWorkItemForUpdate is the UpdateByID load path: the row is locked FOR UPDATE until the
// transaction ends.
func loadWorkItemForUpdate(ctx context.Context, q *db.Queries, tenantID tenancy.ID, id workitem.ID) (*workitem.WorkItem, error) {
	tid, lid, err := parseTenantAndID(tenantID, id)
	if err != nil {
		return nil, err
	}
	row, err := q.GetWorkItemByIDForUpdate(ctx, db.GetWorkItemByIDForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(lid)})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, workitem.ErrNotFound
		}
		return nil, fmt.Errorf("tasks repo: lock by id: %w", err)
	}
	return getByIDForUpdateRowToWorkItem(row)
}

func parseTenantAndID(tenantID tenancy.ID, id workitem.ID) (uuid.UUID, uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("tasks repo: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("tasks repo: parse id %q: %w", id, err)
	}
	return tid, lid, nil
}

func insertWorkItemRow(ctx context.Context, q *db.Queries, w *workitem.WorkItem) error {
	lid, err := uuid.Parse(w.ID().String())
	if err != nil {
		return fmt.Errorf("tasks repo: parse id %q: %w", w.ID(), err)
	}
	tid, err := uuid.Parse(w.TenantID().String())
	if err != nil {
		return fmt.Errorf("tasks repo: parse tenant id %q: %w", w.TenantID(), err)
	}
	src := w.Source()
	reviews, err := reviewsToJSON(w.Reviews())
	if err != nil {
		return fmt.Errorf("tasks repo: encode reviews: %w", err)
	}
	err = q.InsertWorkItem(ctx, db.InsertWorkItemParams{
		ID:                     pgconv.PgUUID(lid),
		TenantID:               pgconv.PgUUID(tid),
		Type:                   w.Type().String(),
		Priority:               w.Priority().String(),
		State:                  w.State().String(),
		Title:                  w.Title(),
		Description:            w.Description(),
		AssignedToMembershipID: pgUUIDOpt(w.AssignedToMembershipID()),
		AssignedByMembershipID: pgUUIDOpt(w.AssignedByMembershipID()),
		DueAt:                  pgconv.PgRequiredTimestamp(w.DueAt()),
		CompletedAt:            pgconv.PgTimestamp(w.CompletedAt()),
		CancelledAt:            pgconv.PgTimestamp(w.CancelledAt()),
		CancellationReason:     w.CancellationReason(),
		BatchID:                pgUUIDOpt(w.BatchID()),
		SourceModule:           src.Module,
		SourceEntityType:       pgconv.ZeroToNil(src.EntityType),
		SourceEntityID:         pgconv.ZeroToNil(src.EntityID),
		LeadID:                 pgUUIDOpt(w.LeadID()),
		CreatedAt:              pgconv.PgRequiredTimestamp(w.CreatedAt()),
		CreatedByMembershipID:  pgUUIDOpt(w.CreatedByMembershipID()),
		ReviewRequired:         w.ReviewRequired(),
		ReviewerMembershipID:   pgUUIDOpt(w.ReviewerID()),
		Reviews:                reviews,
		RemindBeforeMinutes:    int32(w.RemindBeforeMinutes()), //nolint:gosec // at most 1440
		RemindedAt:             pgconv.PgTimestamp(w.RemindedAt()),
		SeriesID:               pgUUIDOpt(w.SeriesID()),
		SeriesOccurrenceDate:   pgconv.PgDate(w.OccurrenceDate()),
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && (pgErr.ConstraintName == "uq_tasks_source_open" || pgErr.ConstraintName == "uq_tasks_series_occurrence") {
			return workitem.ErrAlreadyExistsForSource
		}
		return fmt.Errorf("tasks repo: insert: %w", err)
	}
	return nil
}

// persistWorkItemState writes the aggregate back. The one guard against a concurrent writer is the row
// lock the load took (GetWorkItemByIDForUpdate): the task cannot change between that load and this
// write, so exactly one row is affected; anything else is a defect, never a conflict to report.
func persistWorkItemState(ctx context.Context, q *db.Queries, w *workitem.WorkItem) error {
	tid, lid, err := parseTenantAndID(w.TenantID(), w.ID())
	if err != nil {
		return err
	}
	reviews, err := reviewsToJSON(w.Reviews())
	if err != nil {
		return err
	}
	n, err := q.UpdateWorkItem(ctx, db.UpdateWorkItemParams{
		TenantID:               pgconv.PgUUID(tid),
		ID:                     pgconv.PgUUID(lid),
		Priority:               w.Priority().String(),
		State:                  w.State().String(),
		Title:                  w.Title(),
		Description:            w.Description(),
		AssignedToMembershipID: pgUUIDOpt(w.AssignedToMembershipID()),
		AssignedByMembershipID: pgUUIDOpt(w.AssignedByMembershipID()),
		DueAt:                  pgconv.PgRequiredTimestamp(w.DueAt()),
		CompletedAt:            pgconv.PgTimestamp(w.CompletedAt()),
		CancelledAt:            pgconv.PgTimestamp(w.CancelledAt()),
		CancellationReason:     w.CancellationReason(),
		Reviews:                reviews,
		RemindedAt:             pgconv.PgTimestamp(w.RemindedAt()),
	})
	if err != nil {
		return fmt.Errorf("tasks repo: update: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("tasks repo: update of the locked task %s affected %d rows, want 1", w.ID(), n)
	}
	return nil
}

func drainWorkItemEvents(ctx context.Context, tx pgx.Tx, w *workitem.WorkItem) error {
	evs := w.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(w.TenantID().String())
	if err != nil {
		return fmt.Errorf("tasks repo: parse tenant id %q: %w", w.TenantID(), err)
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
		// the trail of a reassignment is written in the same transaction as the move (ADR 0076 A1)
		if re, ok := e.(workitem.ReassignedEvent); ok {
			if err := recordReassignment(ctx, tx, re); err != nil {
				return err
			}
		}
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("tasks repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}
