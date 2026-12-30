// Package adapters holds the people module's pg repositories and outbox drain.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters/db"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
	"github.com/leadkart/leadkart-go/internal/people/integrationevents"
)

// activeDateIndex allows one active holiday per date.
const activeDateIndex = "uq_holidays_active_date"

// store is what every people repository shares: tenant-scoped transactions under RLS.
type store struct {
	tx *pg.Transactor
	q  *db.Queries
}

func newStore(pool *pgxpool.Pool, tx *pg.Transactor) store { return store{tx: tx, q: db.New(pool)} }

// runInTx joins the surrounding UoW tx, else opens a tenant-scoped one.
func (s store) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(context.Context, pgx.Tx, *db.Queries, uuid.UUID) error) error {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("people repo: parse tenant id: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, tx, s.q.WithTx(tx), tid) }
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	// TxScopeTenant: the pool hook sets app.tenant_id, so RLS applies to every statement.
	return s.tx.WithinTxPgxTenant(ctx, tenantID, run)
}

// publish writes the outbox rows of the drained domain events in the aggregate's transaction.
func publish[E any](ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, events []E) error {
	if len(events) == 0 {
		return nil
	}
	mapped := make([]integrationevents.Event, 0, len(events))
	for _, e := range events {
		ie, err := integrationevents.FromDomainEvent(e)
		if err != nil {
			return fmt.Errorf("people repo: map event: %w", err)
		}
		mapped = append(mapped, ie)
	}
	return messaging.PublishOutbox(ctx, tx, integrationevents.Topic, tenantID, mapped)
}

// PolicyRepository stores [workdaypolicy.Policy].
type PolicyRepository struct{ store }

// NewPolicyRepository wires the repository.
func NewPolicyRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PolicyRepository {
	return &PolicyRepository{newStore(pool, tx)}
}

var _ workdaypolicy.Repository = (*PolicyRepository)(nil)

// GetByID answers the stored policy, or the defaults at version 0.
func (r *PolicyRepository) GetByID(ctx context.Context, tenantID tenancy.ID) (*workdaypolicy.Policy, error) {
	var out *workdaypolicy.Policy
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetWorkdayPolicy(ctx, pgconv.PgUUID(tid))
		// Not a NotFound: a company with no stored policy reads as the defaults.
		if errors.Is(err, pgx.ErrNoRows) {
			out, err = workdaypolicy.New(tenantID)
			return err
		}
		if err != nil {
			return fmt.Errorf("people repo: get workday policy: %w", err)
		}
		out = toPolicy(tenantID, row)
		return nil
	})
	return out, err
}

// UpdateByID locks the policy row (creating it at version 0 when absent), mutates and persists.
func (r *PolicyRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, fn func(*workdaypolicy.Policy) (bool, error)) error {
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		d := workdaypolicy.Defaults()
		if err := q.InsertWorkdayPolicyIfAbsent(ctx, db.InsertWorkdayPolicyIfAbsentParams{
			TenantID: pgconv.PgUUID(tid), WorkStartMinute: int32(d.WorkStartMinute), LateGraceMinutes: int32(d.LateGraceMinutes), //nolint:gosec // bounded by the aggregate
			HalfDayMinMinutes: int32(d.HalfDayMinMinutes), FullDayMinMinutes: int32(d.FullDayMinMinutes), //nolint:gosec // bounded by the aggregate
			WeeklyOffWeekdays: toInt16s(d.WeeklyOffWeekdays), SaturdayOffWeeks: toInt16s(d.SaturdayOffWeeks),
			LeaveYearStartMonth: int16(d.LeaveYearStartMonth),                                    //nolint:gosec // bounded by the aggregate
			ReportMode:          string(d.ReportMode), ReportDueMinute: int32(d.ReportDueMinute), //nolint:gosec // bounded by the aggregate
			UpdatedAt: pgconv.PgRequiredTimestamp(time.Unix(0, 0)),
		}); err != nil {
			return fmt.Errorf("people repo: create workday policy: %w", err)
		}
		row, err := q.GetWorkdayPolicyForUpdate(ctx, pgconv.PgUUID(tid))
		if err != nil {
			return fmt.Errorf("people repo: lock workday policy: %w", err)
		}
		p := toPolicy(tenantID, row)
		persist, err := fn(p)
		if err != nil || !persist {
			return err
		}
		s := p.Settings()
		if err := q.UpdateWorkdayPolicy(ctx, db.UpdateWorkdayPolicyParams{
			TenantID: pgconv.PgUUID(tid), Version: p.Version(),
			WorkStartMinute: int32(s.WorkStartMinute), LateGraceMinutes: int32(s.LateGraceMinutes), //nolint:gosec // bounded by the aggregate
			HalfDayMinMinutes: int32(s.HalfDayMinMinutes), FullDayMinMinutes: int32(s.FullDayMinMinutes), //nolint:gosec // bounded by the aggregate
			WeeklyOffWeekdays: toInt16s(s.WeeklyOffWeekdays), SaturdayOffWeeks: toInt16s(s.SaturdayOffWeeks),
			LeaveYearStartMonth: int16(s.LeaveYearStartMonth),                                    //nolint:gosec // bounded by the aggregate
			ReportMode:          string(s.ReportMode), ReportDueMinute: int32(s.ReportDueMinute), //nolint:gosec // bounded by the aggregate
			UpdatedAt: pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		}); err != nil {
			return fmt.Errorf("people repo: update workday policy: %w", err)
		}
		return publish(ctx, tx, tid, p.PullEvents())
	})
}

func toPolicy(tenantID tenancy.ID, row db.PeopleWorkdayPolicy) *workdaypolicy.Policy {
	return workdaypolicy.UnmarshalFromDB(tenantID, row.Version, workdaypolicy.Settings{
		WorkStartMinute: int(row.WorkStartMinute), LateGraceMinutes: int(row.LateGraceMinutes),
		HalfDayMinMinutes: int(row.HalfDayMinMinutes), FullDayMinMinutes: int(row.FullDayMinMinutes),
		WeeklyOffWeekdays: fromInt16s[time.Weekday](row.WeeklyOffWeekdays), SaturdayOffWeeks: fromInt16s[int](row.SaturdayOffWeeks),
		LeaveYearStartMonth: time.Month(row.LeaveYearStartMonth),
		ReportMode:          workdaypolicy.ReportMode(row.ReportMode), ReportDueMinute: int(row.ReportDueMinute),
	}, pgconv.TimeFromPg(row.UpdatedAt))
}

func toInt16s[T ~int](in []T) []int16 {
	out := make([]int16, len(in))
	for i, v := range in {
		out[i] = int16(v) //nolint:gosec // weekdays and month weeks
	}
	return out
}

func fromInt16s[T ~int](in []int16) []T {
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = T(v)
	}
	return out
}

// HolidayRepository stores [holiday.Holiday].
type HolidayRepository struct{ store }

// NewHolidayRepository wires the repository.
func NewHolidayRepository(pool *pgxpool.Pool, tx *pg.Transactor) *HolidayRepository {
	return &HolidayRepository{newStore(pool, tx)}
}

var _ holiday.Repository = (*HolidayRepository)(nil)

// Add satisfies [holiday.Repository].
func (r *HolidayRepository) Add(ctx context.Context, h *holiday.Holiday) error {
	s := h.Snapshot()
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		id, err := uuid.Parse(string(s.ID))
		if err != nil {
			return fmt.Errorf("people repo: parse holiday id: %w", err)
		}
		if err := q.InsertHoliday(ctx, db.InsertHolidayParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), OnDate: pgconv.PgDate(s.OnDate),
			Name: s.Name, Kind: string(s.Kind), Active: s.Active, DeactivationReason: s.DeactivationReason,
		}); err != nil {
			return holidayWriteError("add holiday", err)
		}
		return publish(ctx, tx, tid, h.PullEvents())
	})
}

// UpdateByID satisfies [holiday.Repository].
func (r *HolidayRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id holiday.ID, fn func(*holiday.Holiday) (bool, error)) error {
	hid, err := uuid.Parse(string(id))
	if err != nil {
		return holiday.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetHolidayForUpdate(ctx, db.GetHolidayForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(hid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return holiday.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock holiday: %w", err)
		}
		h := toHoliday(row)
		persist, err := fn(h)
		if err != nil || !persist {
			return err
		}
		s := h.Snapshot()
		if err := q.UpdateHoliday(ctx, db.UpdateHolidayParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(hid),
			Name: s.Name, Active: s.Active, DeactivationReason: s.DeactivationReason,
		}); err != nil {
			return holidayWriteError("update holiday", err)
		}
		return publish(ctx, tx, tid, h.PullEvents())
	})
}

// ListInRange answers the holidays dated from..to inclusive, date order, inactive ones included.
func (r *HolidayRepository) ListInRange(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]*holiday.Holiday, error) {
	var out []*holiday.Holiday
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListHolidaysInRange(ctx, db.ListHolidaysInRangeParams{
			TenantID: pgconv.PgUUID(tid), FromDate: pgconv.PgDate(from), ToDate: pgconv.PgDate(to),
		})
		if err != nil {
			return fmt.Errorf("people repo: list holidays: %w", err)
		}
		out = make([]*holiday.Holiday, 0, len(rows))
		for _, row := range rows {
			out = append(out, toHoliday(row))
		}
		return nil
	})
	return out, err
}

func holidayWriteError(what string, err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == activeDateIndex {
		return holiday.ErrDateTaken
	}
	return fmt.Errorf("people repo: %s: %w", what, err)
}

func toHoliday(row db.PeopleHoliday) *holiday.Holiday {
	return holiday.UnmarshalFromDB(holiday.Snapshot{
		ID: holiday.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		OnDate: pgconv.TimeFromPgDate(row.OnDate), Name: row.Name, Kind: holiday.Kind(row.Kind),
		Active: row.Active, DeactivationReason: row.DeactivationReason,
	})
}

// TenantsGrantingLeave answers the companies with a type the yearly job grants.
func (r *LeaveTypeRepository) TenantsGrantingLeave(ctx context.Context) ([]tenancy.ID, error) {
	var out []tenancy.ID
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListTenantsGrantingLeave(ctx)
		if err != nil {
			return fmt.Errorf("people repo: tenants granting leave: %w", err)
		}
		for _, id := range rows {
			out = append(out, tenancy.ID(uuidString(id)))
		}
		return nil
	})
	return out, err
}
