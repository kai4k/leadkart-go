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
	"github.com/leadkart/leadkart-go/internal/people/domain/perfreview"
)

// reviewMemberMonthIndex allows one review per member and month.
const reviewMemberMonthIndex = "performance_reviews_member_month"

// ReviewRepository stores [perfreview.Review].
type ReviewRepository struct{ store }

// NewReviewRepository wires the repository.
func NewReviewRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ReviewRepository {
	return &ReviewRepository{newStore(pool, tx)}
}

var (
	_ perfreview.Repository = (*ReviewRepository)(nil)
	_ query.ReviewReadModel = (*ReviewRepository)(nil)
)

// Add satisfies [perfreview.Repository].
func (r *ReviewRepository) Add(ctx context.Context, review *perfreview.Review) error {
	s := review.Snapshot()
	ids, err := parseUUIDs(string(s.ID), s.Member, s.Reviewer)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		err := q.InsertPerformanceReview(ctx, db.InsertPerformanceReviewParams{
			ID: pgconv.PgUUID(ids[0]), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(ids[1]),
			PeriodMonth: pgconv.PgDate(s.PeriodMonth), ReviewerMembershipID: pgconv.PgUUID(ids[2]), Rating: toRating(s.Content.Rating),
			Strengths: s.Content.Strengths, Improvements: s.Content.Improvements, Goals: s.Content.Goals, ManagerNote: s.Content.ManagerNote,
			State: string(s.State), SharedAt: pgconv.PgTimestamp(s.SharedAt), AmendedAt: pgconv.PgTimestamp(s.AmendedAt),
			AcknowledgedAt: pgconv.PgTimestamp(s.AcknowledgedAt), AckComment: s.AckComment,
			CreatedAt: pgconv.PgRequiredTimestamp(s.CreatedAt), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt),
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == reviewMemberMonthIndex {
			return perfreview.ErrExists
		}
		if err != nil {
			return fmt.Errorf("people repo: add review: %w", err)
		}
		return publish(ctx, tx, tid, review.PullEvents())
	})
}

// GetByID satisfies [perfreview.Repository].
func (r *ReviewRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id perfreview.ID) (*perfreview.Review, error) {
	rid, err := uuid.Parse(string(id))
	if err != nil {
		return nil, perfreview.ErrNotFound
	}
	var out *perfreview.Review
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetPerformanceReview(ctx, db.GetPerformanceReviewParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return perfreview.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: get review: %w", err)
		}
		out = perfreview.UnmarshalFromDB(toReview(row))
		return nil
	})
	return out, err
}

// UpdateByID satisfies [perfreview.Repository].
func (r *ReviewRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id perfreview.ID, fn func(*perfreview.Review) (bool, error)) error {
	rid, err := uuid.Parse(string(id))
	if err != nil {
		return perfreview.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetPerformanceReviewForUpdate(ctx, db.GetPerformanceReviewForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return perfreview.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock review: %w", err)
		}
		review := perfreview.UnmarshalFromDB(toReview(row))
		persist, err := fn(review)
		if err != nil || !persist {
			return err
		}
		s := review.Snapshot()
		if err := q.UpdatePerformanceReview(ctx, db.UpdatePerformanceReviewParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid), Rating: toRating(s.Content.Rating),
			Strengths: s.Content.Strengths, Improvements: s.Content.Improvements, Goals: s.Content.Goals, ManagerNote: s.Content.ManagerNote,
			State: string(s.State), SharedAt: pgconv.PgTimestamp(s.SharedAt), AmendedAt: pgconv.PgTimestamp(s.AmendedAt),
			AcknowledgedAt: pgconv.PgTimestamp(s.AcknowledgedAt), AckComment: s.AckComment, UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt),
		}); err != nil {
			return fmt.Errorf("people repo: update review: %w", err)
		}
		return publish(ctx, tx, tid, review.PullEvents())
	})
}

// List satisfies [query.ReviewReadModel].
func (r *ReviewRepository) List(ctx context.Context, in query.ListReviewsQuery) (pagination.Page[perfreview.Snapshot], error) {
	var none pagination.Page[perfreview.Snapshot]
	tid, err := uuid.Parse(in.TenantID.String())
	if err != nil {
		return none, fmt.Errorf("people repo: parse tenant id: %w", err)
	}
	var state *string
	if in.State != perfreview.AnyState {
		state = new(string(in.State))
	}
	var month pgtype.Date
	if !in.Month.IsZero() {
		month = pgconv.PgDate(in.Month)
	}
	return pg.KeysetPage(ctx, r.tx, in.TenantID, in.PageSize, pagination.ListPeopleReviews,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.PeoplePerformanceReview, error) {
			var after pgtype.Date
			if !in.Cursor.SortValue.IsZero() {
				after = pgconv.PgDate(in.Cursor.SortValue)
			}
			return r.q.WithTx(tx).ListPerformanceReviews(ctx, db.ListPerformanceReviewsParams{
				TenantID: pgconv.PgUUID(tid), Members: memberFilter(in.Members), Viewer: optionalUUID(in.Viewer), State: state, Month: month,
				AfterMonth: after, AfterID: optionalUUID(in.Cursor.ID), PageSize: limit,
			})
		},
		toReview,
		func(s perfreview.Snapshot) pagination.Cursor {
			return pagination.Cursor{Key: query.SortPeriodDesc, SortValue: s.PeriodMonth, ID: string(s.ID)}
		})
}

func toRating(n *int) *int16 {
	if n == nil {
		return nil
	}
	return new(int16(*n)) //nolint:gosec // the aggregate bounds a rating to 1-5.
}

func toReview(row db.PeoplePerformanceReview) perfreview.Snapshot {
	var rating *int
	if row.Rating != nil {
		rating = new(int(*row.Rating))
	}
	return perfreview.Snapshot{
		ID: perfreview.ID(uuidString(row.ID)), TenantID: tenancy.ID(uuidString(row.TenantID)), Member: uuidString(row.MembershipID),
		PeriodMonth: pgconv.TimeFromPgDate(row.PeriodMonth), Reviewer: uuidString(row.ReviewerMembershipID),
		Content: perfreview.Content{
			Rating: rating, Strengths: row.Strengths, Improvements: row.Improvements, Goals: row.Goals, ManagerNote: row.ManagerNote,
		},
		State: perfreview.State(row.State), SharedAt: pgconv.TimeFromPg(row.SharedAt), AmendedAt: pgconv.TimeFromPg(row.AmendedAt),
		AcknowledgedAt: pgconv.TimeFromPg(row.AcknowledgedAt), AckComment: row.AckComment,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}
}

// ListMonth satisfies [query.ReviewReadModel].
func (r *ReviewRepository) ListMonth(ctx context.Context, tenantID tenancy.ID, members []string, month time.Time) ([]perfreview.Snapshot, error) {
	var out []perfreview.Snapshot
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListPerformanceReviewsByMonth(ctx, db.ListPerformanceReviewsByMonthParams{
			TenantID: pgconv.PgUUID(tid), PeriodMonth: pgconv.PgDate(month), Members: memberFilter(members),
		})
		if err != nil {
			return fmt.Errorf("people repo: list month reviews: %w", err)
		}
		for _, row := range rows {
			out = append(out, toReview(row))
		}
		return nil
	})
	return out, err
}
