package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters/db"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// LeaveTypeRepository stores [leavetype.Type].
type LeaveTypeRepository struct{ store }

// NewLeaveTypeRepository wires the repository.
func NewLeaveTypeRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeaveTypeRepository {
	return &LeaveTypeRepository{newStore(pool, tx)}
}

var _ leavetype.Repository = (*LeaveTypeRepository)(nil)

// Add satisfies [leavetype.Repository].
func (r *LeaveTypeRepository) Add(ctx context.Context, t *leavetype.Type) error {
	s := t.Snapshot()
	id, err := uuid.Parse(string(s.ID))
	if err != nil {
		return fmt.Errorf("people repo: parse id: %w", err)
	}
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		err := q.InsertLeaveType(ctx, db.InsertLeaveTypeParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), Code: s.Code, Name: s.Name, Paid: s.Paid, Unlimited: s.Unlimited,
			YearlyQuotaHalfDays: int32(s.YearlyQuotaHalfDays), CarryForwardMaxHalfDays: int32(s.CarryForwardMaxHalfDays), //nolint:gosec // bounded by the domain
			HalfDayAllowed: s.HalfDayAllowed, Active: s.Active,
		})
		if err != nil {
			return leaveTypeWriteError(err)
		}
		return publish(ctx, tx, tid, t.PullEvents())
	})
}

// UpdateByID satisfies [leavetype.Repository].
func (r *LeaveTypeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id leavetype.ID, fn func(*leavetype.Type) (bool, error)) error {
	tyID, err := uuid.Parse(string(id))
	if err != nil {
		return leavetype.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetLeaveTypeForUpdate(ctx, db.GetLeaveTypeForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(tyID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return leavetype.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock leave type: %w", err)
		}
		t := toLeaveType(row)
		persist, err := fn(t)
		if err != nil || !persist {
			return err
		}
		s := t.Snapshot()
		if err := q.UpdateLeaveType(ctx, db.UpdateLeaveTypeParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(tyID), Code: s.Code, Name: s.Name, Paid: s.Paid, Unlimited: s.Unlimited,
			YearlyQuotaHalfDays: int32(s.YearlyQuotaHalfDays), CarryForwardMaxHalfDays: int32(s.CarryForwardMaxHalfDays), //nolint:gosec // bounded by the domain
			HalfDayAllowed: s.HalfDayAllowed, Active: s.Active,
		}); err != nil {
			return leaveTypeWriteError(err)
		}
		return publish(ctx, tx, tid, t.PullEvents())
	})
}

// GetByID satisfies [leavetype.Repository].
func (r *LeaveTypeRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id leavetype.ID) (*leavetype.Type, error) {
	tyID, err := uuid.Parse(string(id))
	if err != nil {
		return nil, leavetype.ErrNotFound
	}
	var out *leavetype.Type
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetLeaveType(ctx, db.GetLeaveTypeParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(tyID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return leavetype.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: get leave type: %w", err)
		}
		out = toLeaveType(row)
		return nil
	})
	return out, err
}

// ListAll satisfies [leavetype.Repository].
func (r *LeaveTypeRepository) ListAll(ctx context.Context, tenantID tenancy.ID, activeOnly bool) ([]*leavetype.Type, error) {
	var out []*leavetype.Type
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListLeaveTypes(ctx, db.ListLeaveTypesParams{TenantID: pgconv.PgUUID(tid), ActiveOnly: activeOnly})
		if err != nil {
			return fmt.Errorf("people repo: list leave types: %w", err)
		}
		for _, row := range rows {
			out = append(out, toLeaveType(row))
		}
		return nil
	})
	return out, err
}

func toLeaveType(row db.PeopleLeaveType) *leavetype.Type {
	return leavetype.UnmarshalFromDB(leavetype.Snapshot{
		ID: leavetype.ID(uuidString(row.ID)), TenantID: tenancy.ID(uuidString(row.TenantID)), Active: row.Active,
		Rules: leavetype.Rules{
			Code: row.Code, Name: row.Name, Paid: row.Paid, Unlimited: row.Unlimited,
			YearlyQuotaHalfDays: int(row.YearlyQuotaHalfDays), CarryForwardMaxHalfDays: int(row.CarryForwardMaxHalfDays),
			HalfDayAllowed: row.HalfDayAllowed,
		},
	})
}

func leaveTypeWriteError(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation {
		switch pgErr.ConstraintName {
		case "uq_leave_types_code":
			return leavetype.ErrCodeTaken
		case "uq_leave_types_name":
			return leavetype.ErrNameTaken
		}
	}
	return fmt.Errorf("people repo: write leave type: %w", err)
}
