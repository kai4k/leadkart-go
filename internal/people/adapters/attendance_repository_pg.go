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

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters/db"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// memberDateIndex allows one day per member and date.
const memberDateIndex = "uq_attendance_days_member_date"

// AttendanceRepository stores [attendance.Day].
type AttendanceRepository struct{ store }

// NewAttendanceRepository wires the repository.
func NewAttendanceRepository(pool *pgxpool.Pool, tx *pg.Transactor) *AttendanceRepository {
	return &AttendanceRepository{newStore(pool, tx)}
}

var (
	_ attendance.Repository = (*AttendanceRepository)(nil)
	_ query.DayLister       = (*AttendanceRepository)(nil)
)

// Add satisfies [attendance.Repository].
func (r *AttendanceRepository) Add(ctx context.Context, d *attendance.Day) error {
	s := d.Snapshot()
	id, err := uuid.Parse(string(s.ID))
	if err != nil {
		return fmt.Errorf("people repo: parse day id: %w", err)
	}
	member, err := uuid.Parse(s.Member)
	if err != nil {
		return fmt.Errorf("people repo: parse membership id: %w", err)
	}
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		err := q.InsertAttendanceDay(ctx, db.InsertAttendanceDayParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(member),
			BusinessDate: pgconv.PgDate(s.BusinessDate), StartedAt: pgconv.PgRequiredTimestamp(s.StartedAt),
			EndedAt: pgconv.PgTimestamp(s.EndedAt), LateMinutes: int32(s.LateMinutes), WorkedMinutes: int32(s.WorkedMinutes), //nolint:gosec // minutes of a day
			StartNote: s.StartNote, EndNote: s.EndNote,
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == memberDateIndex {
			return attendance.ErrAlreadyStarted
		}
		if err != nil {
			return fmt.Errorf("people repo: add day: %w", err)
		}
		return publish(ctx, tx, tid, d.PullEvents())
	})
}

// GetByID satisfies [attendance.Repository].
func (r *AttendanceRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id attendance.ID) (*attendance.Day, error) {
	did, err := uuid.Parse(string(id))
	if err != nil {
		return nil, attendance.ErrNotFound
	}
	return r.one(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid uuid.UUID) (db.PeopleAttendanceDay, error) {
		return q.GetAttendanceDay(ctx, db.GetAttendanceDayParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(did)})
	})
}

// GetByMemberDate satisfies [attendance.Repository].
func (r *AttendanceRepository) GetByMemberDate(ctx context.Context, tenantID tenancy.ID, member string, date time.Time) (*attendance.Day, error) {
	mid, err := uuid.Parse(member)
	if err != nil {
		return nil, attendance.ErrNotFound
	}
	return r.one(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid uuid.UUID) (db.PeopleAttendanceDay, error) {
		return q.GetAttendanceDayByMemberDate(ctx, db.GetAttendanceDayByMemberDateParams{
			TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(mid), BusinessDate: pgconv.PgDate(date),
		})
	})
}

func (r *AttendanceRepository) one(ctx context.Context, tenantID tenancy.ID, get func(context.Context, *db.Queries, uuid.UUID) (db.PeopleAttendanceDay, error)) (*attendance.Day, error) {
	var out *attendance.Day
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := get(ctx, q, tid)
		if errors.Is(err, pgx.ErrNoRows) {
			return attendance.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: get day: %w", err)
		}
		out = toDay(row)
		return nil
	})
	return out, err
}

// UpdateByID satisfies [attendance.Repository].
func (r *AttendanceRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id attendance.ID, fn func(*attendance.Day) (bool, error)) error {
	did, err := uuid.Parse(string(id))
	if err != nil {
		return attendance.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetAttendanceDayForUpdate(ctx, db.GetAttendanceDayForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(did)})
		if errors.Is(err, pgx.ErrNoRows) {
			return attendance.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock day: %w", err)
		}
		d := toDay(row)
		persist, err := fn(d)
		if err != nil || !persist {
			return err
		}
		s := d.Snapshot()
		if err := q.UpdateAttendanceDay(ctx, db.UpdateAttendanceDayParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(did),
			StartedAt: pgconv.PgRequiredTimestamp(s.StartedAt), LateMinutes: int32(s.LateMinutes), //nolint:gosec // minutes of a day
			EndedAt: pgconv.PgTimestamp(s.EndedAt), WorkedMinutes: int32(s.WorkedMinutes), EndNote: s.EndNote, //nolint:gosec // minutes of a day
		}); err != nil {
			return fmt.Errorf("people repo: update day: %w", err)
		}
		return publish(ctx, tx, tid, d.PullEvents())
	})
}

// ListByMember satisfies [query.DayLister].
func (r *AttendanceRepository) ListByMember(ctx context.Context, in query.ListDaysQuery) (pagination.Page[*attendance.Day], error) {
	mid, err := uuid.Parse(in.Member)
	if err != nil {
		return pagination.Page[*attendance.Day]{Items: []*attendance.Day{}}, nil
	}
	tid, err := uuid.Parse(in.TenantID.String())
	if err != nil {
		return pagination.Page[*attendance.Day]{}, fmt.Errorf("people repo: parse tenant id: %w", err)
	}
	var past pgtype.Date
	if !in.Cursor.SortValue.IsZero() {
		past = pgconv.PgDate(in.Cursor.SortValue)
	}
	return pg.KeysetPage(ctx, r.tx, in.TenantID, in.PageSize, pagination.ListPeopleAttendanceDays,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.PeopleAttendanceDay, error) {
			q := r.q.WithTx(tx)
			if in.OldestFirst {
				return q.ListAttendanceDaysOldestFirst(ctx, db.ListAttendanceDaysOldestFirstParams{
					TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(mid),
					FromDate: pgconv.PgDate(in.From), ToDate: pgconv.PgDate(in.To), After: past, PageSize: limit,
				})
			}
			return q.ListAttendanceDaysNewestFirst(ctx, db.ListAttendanceDaysNewestFirstParams{
				TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(mid),
				FromDate: pgconv.PgDate(in.From), ToDate: pgconv.PgDate(in.To), Before: past, PageSize: limit,
			})
		},
		toDay,
		func(d *attendance.Day) pagination.Cursor {
			s := d.Snapshot()
			sort := "date:desc"
			if in.OldestFirst {
				sort = "date:asc"
			}
			return pagination.Cursor{Key: sort, SortValue: s.BusinessDate, ID: string(s.ID)}
		})
}

// ListBetween satisfies [query.RangeLister].
func (r *AttendanceRepository) ListBetween(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]*attendance.Day, error) {
	var out []*attendance.Day
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListAttendanceDaysBetween(ctx, db.ListAttendanceDaysBetweenParams{
			TenantID: pgconv.PgUUID(tid), FromDate: pgconv.PgDate(from), ToDate: pgconv.PgDate(to),
		})
		if err != nil {
			return fmt.Errorf("people repo: list days: %w", err)
		}
		for _, row := range rows {
			out = append(out, toDay(row))
		}
		return nil
	})
	return out, err
}

func toDay(row db.PeopleAttendanceDay) *attendance.Day {
	return attendance.UnmarshalFromDB(attendance.Snapshot{
		ID: attendance.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Member: pgconv.UUIDFromPg(row.MembershipID).String(), BusinessDate: pgconv.TimeFromPgDate(row.BusinessDate),
		StartedAt: pgconv.TimeFromPg(row.StartedAt), EndedAt: pgconv.TimeFromPg(row.EndedAt),
		LateMinutes: int(row.LateMinutes), WorkedMinutes: int(row.WorkedMinutes),
		StartNote: row.StartNote, EndNote: row.EndNote,
	})
}
