package adapters

import (
	"context"
	"errors"
	"fmt"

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
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
)

// pendingCorrectionIndex allows one pending correction per member and date.
const pendingCorrectionIndex = "uq_attendance_corrections_pending"

// The sorts of the correction list.
const (
	sortRequested = "requested:desc"
	sortDate      = "date:desc"
)

// CorrectionRepository stores [correction.Correction].
type CorrectionRepository struct{ store }

// NewCorrectionRepository wires the repository.
func NewCorrectionRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CorrectionRepository {
	return &CorrectionRepository{newStore(pool, tx)}
}

var (
	_ correction.Repository     = (*CorrectionRepository)(nil)
	_ query.CorrectionReadModel = (*CorrectionRepository)(nil)
)

// Add satisfies [correction.Repository].
func (r *CorrectionRepository) Add(ctx context.Context, c *correction.Correction) error {
	s := c.Snapshot()
	ids, err := parseUUIDs(string(s.ID), s.Member, s.RequestedBy)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		err := q.InsertAttendanceCorrection(ctx, db.InsertAttendanceCorrectionParams{
			ID: pgconv.PgUUID(ids[0]), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(ids[1]),
			BusinessDate: pgconv.PgDate(s.BusinessDate), StartAt: pgconv.PgTimestamp(s.StartAt), EndAt: pgconv.PgTimestamp(s.EndAt),
			Reason: s.Reason, State: string(s.State), RequestedBy: pgconv.PgUUID(ids[2]), RequestedAt: pgconv.PgRequiredTimestamp(s.RequestedAt),
			ManagerAtRequest: optionalUUID(s.ManagerAtRequest), DecidedBy: optionalUUID(s.DecidedBy),
			DecidedAt: pgconv.PgTimestamp(s.DecidedAt), DecisionReason: s.DecisionReason,
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == pendingCorrectionIndex {
			return correction.ErrPending
		}
		if err != nil {
			return fmt.Errorf("people repo: add correction: %w", err)
		}
		return publish(ctx, tx, tid, c.PullEvents())
	})
}

// GetByID satisfies [correction.Repository].
func (r *CorrectionRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id correction.ID) (*correction.Correction, error) {
	cid, err := uuid.Parse(string(id))
	if err != nil {
		return nil, correction.ErrNotFound
	}
	var out *correction.Correction
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetAttendanceCorrection(ctx, db.GetAttendanceCorrectionParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(cid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return correction.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: get correction: %w", err)
		}
		out = toCorrection(row)
		return nil
	})
	return out, err
}

// UpdateByID satisfies [correction.Repository].
func (r *CorrectionRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id correction.ID, fn func(*correction.Correction) (bool, error)) error {
	cid, err := uuid.Parse(string(id))
	if err != nil {
		return correction.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetAttendanceCorrectionForUpdate(ctx, db.GetAttendanceCorrectionForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(cid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return correction.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock correction: %w", err)
		}
		c := toCorrection(row)
		persist, err := fn(c)
		if err != nil || !persist {
			return err
		}
		s := c.Snapshot()
		if err := q.UpdateAttendanceCorrection(ctx, db.UpdateAttendanceCorrectionParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(cid), State: string(s.State),
			DecidedBy: optionalUUID(s.DecidedBy), DecidedAt: pgconv.PgTimestamp(s.DecidedAt), DecisionReason: s.DecisionReason,
		}); err != nil {
			return fmt.Errorf("people repo: update correction: %w", err)
		}
		return publish(ctx, tx, tid, c.PullEvents())
	})
}

// List satisfies [query.CorrectionReadModel].
func (r *CorrectionRepository) List(ctx context.Context, in query.ListCorrectionsQuery) (pagination.Page[*correction.Correction], error) {
	tid, err := uuid.Parse(in.TenantID.String())
	if err != nil {
		return pagination.Page[*correction.Correction]{}, fmt.Errorf("people repo: parse tenant id: %w", err)
	}
	var members []pgtype.UUID
	if in.Members != nil {
		members = make([]pgtype.UUID, 0, len(in.Members))
		for _, m := range in.Members {
			if id, err := uuid.Parse(m); err == nil {
				members = append(members, pgconv.PgUUID(id))
			}
		}
	}
	var state *string
	if in.State != correction.AnyState {
		state = new(string(in.State))
	}
	var from, to pgtype.Date
	if !in.From.IsZero() {
		from = pgconv.PgDate(in.From)
	}
	if !in.To.IsZero() {
		to = pgconv.PgDate(in.To)
	}
	var beforeID pgtype.UUID
	if id, err := uuid.Parse(in.Cursor.ID); err == nil {
		beforeID = pgconv.PgUUID(id)
	}
	return pg.KeysetPage(ctx, r.tx, in.TenantID, in.PageSize, pagination.ListPeopleAttendanceCorrections,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.PeopleAttendanceCorrection, error) {
			q := r.q.WithTx(tx)
			if in.ByDate {
				var before pgtype.Date
				if !in.Cursor.SortValue.IsZero() {
					before = pgconv.PgDate(in.Cursor.SortValue)
				}
				return q.ListAttendanceCorrectionsByDate(ctx, db.ListAttendanceCorrectionsByDateParams{
					TenantID: pgconv.PgUUID(tid), Members: members, State: state, FromDate: from, ToDate: to,
					BeforeDate: before, BeforeID: beforeID, PageSize: limit,
				})
			}
			return q.ListAttendanceCorrectionsByRequested(ctx, db.ListAttendanceCorrectionsByRequestedParams{
				TenantID: pgconv.PgUUID(tid), Members: members, State: state, FromDate: from, ToDate: to,
				BeforeAt: pgconv.PgTimestamp(in.Cursor.SortValue), BeforeID: beforeID, PageSize: limit,
			})
		},
		toCorrection,
		func(c *correction.Correction) pagination.Cursor {
			s := c.Snapshot()
			if in.ByDate {
				return pagination.Cursor{Key: sortDate, SortValue: s.BusinessDate, ID: string(s.ID)}
			}
			return pagination.Cursor{Key: sortRequested, SortValue: s.RequestedAt, ID: string(s.ID)}
		})
}

func toCorrection(row db.PeopleAttendanceCorrection) *correction.Correction {
	return correction.UnmarshalFromDB(correction.Snapshot{
		ID: correction.ID(uuidString(row.ID)), TenantID: tenancy.ID(uuidString(row.TenantID)), Member: uuidString(row.MembershipID),
		BusinessDate: pgconv.TimeFromPgDate(row.BusinessDate), StartAt: pgconv.TimeFromPg(row.StartAt), EndAt: pgconv.TimeFromPg(row.EndAt),
		Reason: row.Reason, State: correction.State(row.State), RequestedBy: uuidString(row.RequestedBy),
		RequestedAt: pgconv.TimeFromPg(row.RequestedAt), ManagerAtRequest: uuidString(row.ManagerAtRequest),
		DecidedBy: uuidString(row.DecidedBy), DecidedAt: pgconv.TimeFromPg(row.DecidedAt), DecisionReason: row.DecisionReason,
	})
}

func parseUUIDs(raw ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(raw))
	for i, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("people repo: parse id: %w", err)
		}
		out[i] = id
	}
	return out, nil
}

// optionalUUID maps "" to NULL.
func optionalUUID(s string) pgtype.UUID {
	id, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgconv.PgUUID(id)
}

// uuidString maps NULL to "".
func uuidString(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(u).String()
}
