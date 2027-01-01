package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// TaskSeriesRepository implements [taskseries.Repository]; every call runs under the company's scope except
// [TaskSeriesRepository.ListDue] (a platform-wide scan); the rest is [pg.TxScopeTenant] in effect.
type TaskSeriesRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewTaskSeriesRepository wires the repository.
func NewTaskSeriesRepository(pool *pgxpool.Pool, tx *pg.Transactor) *TaskSeriesRepository {
	return &TaskSeriesRepository{tx: tx, q: db.New(pool)}
}

func (r *TaskSeriesRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(context.Context, pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID, fn)
}

// Add satisfies [taskseries.Repository].
func (r *TaskSeriesRepository) Add(ctx context.Context, s *taskseries.Series) error {
	return r.runInTx(ctx, s.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		p, err := seriesParams(s)
		if err != nil {
			return err
		}
		if err := r.q.WithTx(tx).InsertTaskSeries(ctx, p); err != nil {
			return fmt.Errorf("tasks series repo: insert: %w", err)
		}
		return drainSeriesEvents(ctx, tx, s)
	})
}

// GetByID satisfies [taskseries.Repository].
func (r *TaskSeriesRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id taskseries.ID) (*taskseries.Series, error) {
	var out *taskseries.Series
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		key, err := seriesKey(tenantID, id)
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetTaskSeries(ctx, db.GetTaskSeriesParams(key))
		if err != nil {
			return seriesReadError(err)
		}
		out = seriesFromRow(row)
		return nil
	})
	return out, err
}

// UpdateByID satisfies [taskseries.Repository].
func (r *TaskSeriesRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id taskseries.ID, updateFn func(*taskseries.Series) (bool, error)) error {
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		key, err := seriesKey(tenantID, id)
		if err != nil {
			return err
		}
		q := r.q.WithTx(tx)
		row, err := q.GetTaskSeriesForUpdate(ctx, db.GetTaskSeriesForUpdateParams(key))
		if err != nil {
			return seriesReadError(err)
		}
		s := seriesFromRow(row)
		persist, err := updateFn(s)
		if err != nil || !persist {
			return err
		}
		p, err := seriesParams(s)
		if err != nil {
			return err
		}
		if err := q.UpdateTaskSeries(ctx, db.UpdateTaskSeriesParams{
			TenantID: p.TenantID, ID: p.ID, Title: p.Title, Description: p.Description, Type: p.Type, Priority: p.Priority,
			AssigneeMembershipID: p.AssigneeMembershipID, ReviewRequired: p.ReviewRequired,
			ReviewerMembershipID: p.ReviewerMembershipID, Recurrence: p.Recurrence, Weekdays: p.Weekdays,
			MonthDay: p.MonthDay, DueMinute: p.DueMinute, StartsOn: p.StartsOn, EndsOn: p.EndsOn, NextOn: p.NextOn,
			Active: p.Active, PausedAt: pgconv.PgTimestamp(s.PausedAt()), PausedBy: pgUUIDOpt(s.PausedBy()),
		}); err != nil {
			return fmt.Errorf("tasks series repo: update: %w", err)
		}
		return drainSeriesEvents(ctx, tx, s)
	})
}

// ListPage returns one page in the filter's order; the cursor carries the last row's sort value and id.
func (r *TaskSeriesRepository) ListPage(ctx context.Context, tenantID tenancy.ID, f taskseries.ListFilter, cursor pagination.Cursor, pageSize int) (taskseries.Page, error) {
	size := pagination.ClampPageSize(pageSize)
	var out taskseries.Page
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		assignees, err := pgconv.ParseUUIDs("assignee", f.Assignees)
		if err != nil {
			return err
		}
		var visible []pgtype.UUID // nil is SQL NULL: the whole company
		if f.Visible != nil {
			if visible, err = pgconv.ParseUUIDs("visible member", f.Visible); err != nil {
				return err
			}
		}
		after := cursor.ID
		if after == "" {
			after = pagination.FirstPageIDAsc
		}
		afterID, err := pgconv.ParseUUID("cursor id", after)
		if err != nil {
			return err
		}
		q, limit := r.q.WithTx(tx), int32(size)+1 //nolint:gosec // clamped to at most 200
		var rows []db.TasksTaskSeries
		if f.Order == taskseries.OrderByTitle {
			var title string
			if cursor.Text != nil {
				title = *cursor.Text
			}
			rows, err = q.ListTaskSeriesByTitle(ctx, db.ListTaskSeriesByTitleParams{
				TenantID: tid, Active: f.Active, Assignees: assignees, Visible: visible, CreatedBy: pgUUIDOpt(f.CreatedBy),
				AfterTitle: title, AfterID: afterID, PageSize: limit,
			})
		} else {
			next := pgconv.PgDateBeforeAll()
			if !cursor.SortValue.IsZero() {
				next = pgconv.PgDate(cursor.SortValue)
			}
			rows, err = q.ListTaskSeriesByNext(ctx, db.ListTaskSeriesByNextParams{
				TenantID: tid, Active: f.Active, Assignees: assignees, Visible: visible, CreatedBy: pgUUIDOpt(f.CreatedBy),
				AfterNext: next, AfterID: afterID, PageSize: limit,
			})
		}
		if err != nil {
			return fmt.Errorf("tasks series repo: list: %w", err)
		}
		kind := pagination.ValueTime
		if f.Order == taskseries.OrderByTitle {
			kind = pagination.ValueText
		}
		page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListTasksSeries, tenantID),
			func(row db.TasksTaskSeries) pagination.Cursor {
				c := pagination.Cursor{ID: uuid.UUID(row.ID.Bytes).String(), Key: f.Order}
				if kind == pagination.ValueText {
					title := ""
					if row.TitleKey != nil {
						title = *row.TitleKey
					}
					c.Text = &title
				} else {
					c.SortValue = pgconv.TimeFromPgDate(row.NextOn)
				}
				return c
			})
		if err != nil {
			return fmt.Errorf("tasks series repo: page: %w", err)
		}
		out.NextCursor, out.HasMore = page.NextCursor, page.HasMore
		for _, row := range page.Items {
			out.Items = append(out.Items, seriesFromRow(row))
		}
		return nil
	})
	return out, err
}

// ListDue lists every company's series with an occurrence on or before asOf (platform scope).
func (r *TaskSeriesRepository) ListDue(ctx context.Context, asOf time.Time, limit int) ([]*taskseries.Series, error) {
	var out []*taskseries.Series
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListDueTaskSeries(ctx, db.ListDueTaskSeriesParams{
			AsOf: pgconv.PgDate(asOf), Lim: int32(limit), //nolint:gosec // a small batch constant
		})
		if err != nil {
			return fmt.Errorf("tasks series repo: list due: %w", err)
		}
		for _, row := range rows {
			out = append(out, seriesFromRow(row))
		}
		return nil
	})
	return out, err
}

type tenantRowKey struct {
	TenantID pgtype.UUID
	ID       pgtype.UUID
}

func seriesKey(tenantID tenancy.ID, id taskseries.ID) (tenantRowKey, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return tenantRowKey{}, err
	}
	sid, err := pgconv.ParseUUID("series id", id.String())
	if err != nil {
		return tenantRowKey{}, taskseries.ErrNotFound
	}
	return tenantRowKey{TenantID: tid, ID: sid}, nil
}

func seriesReadError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return taskseries.ErrNotFound
	}
	return fmt.Errorf("tasks series repo: read: %w", err)
}

func seriesParams(s *taskseries.Series) (db.InsertTaskSeriesParams, error) {
	d := s.Definition()
	ids, err := pgconv.ParseUUIDs("series", []string{s.ID().String(), s.TenantID().String(), d.AssigneeID, s.CreatedBy()})
	if err != nil {
		return db.InsertTaskSeriesParams{}, err
	}
	weekdays := make([]int16, 0, len(d.Recurrence.Weekdays))
	for _, w := range d.Recurrence.Weekdays {
		weekdays = append(weekdays, int16(w)) //nolint:gosec // 0 to 6
	}
	return db.InsertTaskSeriesParams{
		ID: ids[0], TenantID: ids[1], AssigneeMembershipID: ids[2], CreatedByMembershipID: ids[3],
		Title: d.Title, Description: d.Description, Type: d.Type.String(), Priority: d.Priority.String(),
		ReviewRequired: d.ReviewRequired, ReviewerMembershipID: pgUUIDOpt(d.ReviewerID),
		Recurrence: string(d.Recurrence.Kind), Weekdays: weekdays,
		MonthDay:  int16(d.Recurrence.MonthDay), //nolint:gosec // 0 to 31
		DueMinute: int32(d.DueMinute),           //nolint:gosec // 0 to 1439
		StartsOn:  pgconv.PgDate(d.StartsOn), EndsOn: pgconv.PgDate(d.EndsOn), NextOn: pgconv.PgDate(s.NextOn()),
		Active: s.Active(), CreatedAt: pgconv.PgTimestamp(s.CreatedAt()),
	}, nil
}

func seriesFromRow(row db.TasksTaskSeries) *taskseries.Series {
	var weekdays []time.Weekday
	for _, w := range row.Weekdays {
		weekdays = append(weekdays, time.Weekday(w))
	}
	return taskseries.UnmarshalFromDB(taskseries.Snapshot{
		ID:       taskseries.ID(uuidText(row.ID)),
		TenantID: tenancy.ID(uuidText(row.TenantID)),
		Definition: taskseries.Definition{
			Title: row.Title, Description: row.Description,
			Type: workitem.Type(row.Type), Priority: workitem.Priority(row.Priority),
			AssigneeID: uuidText(row.AssigneeMembershipID), ReviewRequired: row.ReviewRequired,
			ReviewerID: uuidText(row.ReviewerMembershipID),
			Recurrence: taskseries.Recurrence{Kind: taskseries.Kind(row.Recurrence), Weekdays: weekdays, MonthDay: int(row.MonthDay)},
			DueMinute:  int(row.DueMinute),
			StartsOn:   pgconv.TimeFromPgDate(row.StartsOn), EndsOn: pgconv.TimeFromPgDate(row.EndsOn),
		},
		CreatedBy: uuidText(row.CreatedByMembershipID), CreatedAt: row.CreatedAt.Time, Version: row.Version,
		NextOn: pgconv.TimeFromPgDate(row.NextOn), Active: row.Active,
		PausedAt: row.PausedAt.Time, PausedBy: uuidText(row.PausedBy),
	})
}

func uuidText(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return uuid.UUID(u.Bytes).String()
}

func drainSeriesEvents(ctx context.Context, tx pgx.Tx, s *taskseries.Series) error {
	events, err := mapDomainEvents(s.PullEvents())
	if err != nil {
		return fmt.Errorf("tasks series repo: map events: %w", err)
	}
	if len(events) == 0 {
		return nil
	}
	tid, err := uuid.Parse(s.TenantID().String())
	if err != nil {
		return fmt.Errorf("tasks series repo: tenant id: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, events)
}
