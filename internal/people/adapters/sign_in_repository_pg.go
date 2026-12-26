package adapters

import (
	"context"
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
	"github.com/leadkart/leadkart-go/internal/people/adapters/db"
	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
)

// SignInRepository stores [signin.SignIn].
type SignInRepository struct{ store }

// NewSignInRepository wires the repository.
func NewSignInRepository(pool *pgxpool.Pool, tx *pg.Transactor) *SignInRepository {
	return &SignInRepository{newStore(pool, tx)}
}

var _ signin.Repository = (*SignInRepository)(nil)

// Add satisfies [signin.Repository].
func (r *SignInRepository) Add(ctx context.Context, s *signin.SignIn) error {
	ids, err := parseUUIDs(s.SessionID(), s.Member())
	if err != nil {
		return err
	}
	return r.runInTx(ctx, s.TenantID(), func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		if err := q.InsertSignIn(ctx, db.InsertSignInParams{
			SessionID: pgconv.PgUUID(ids[0]), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(ids[1]),
			SignedInAt: pgconv.PgRequiredTimestamp(s.At()),
		}); err != nil {
			return fmt.Errorf("people repo: add sign-in: %w", err)
		}
		return nil
	})
}

// ListByMember satisfies [signin.Repository].
func (r *SignInRepository) ListByMember(ctx context.Context, in signin.ListQuery) (pagination.Page[signin.SignIn], error) {
	ids, err := parseUUIDs(in.TenantID.String(), in.Member)
	if err != nil {
		return pagination.Page[signin.SignIn]{}, err
	}
	var beforeID pgtype.UUID
	if id, err := uuid.Parse(in.Cursor.ID); err == nil {
		beforeID = pgconv.PgUUID(id)
	}
	return pg.KeysetPage(ctx, r.tx, in.TenantID, in.PageSize, pagination.ListPeopleSignIns,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.PeopleSignIn, error) {
			return r.q.WithTx(tx).ListSignIns(ctx, db.ListSignInsParams{
				TenantID: pgconv.PgUUID(ids[0]), MembershipID: pgconv.PgUUID(ids[1]),
				FromAt: pgconv.PgRequiredTimestamp(in.From), UntilAt: pgconv.PgRequiredTimestamp(in.Until),
				BeforeAt: pgconv.PgTimestamp(in.Cursor.SortValue), BeforeID: beforeID, PageSize: limit,
			})
		},
		func(row db.PeopleSignIn) signin.SignIn {
			return signin.UnmarshalFromDB(signin.Start{
				SessionID: uuidString(row.SessionID), TenantID: tenancy.ID(uuidString(row.TenantID)),
				Member: uuidString(row.MembershipID), At: pgconv.TimeFromPg(row.SignedInAt),
			})
		},
		func(s signin.SignIn) pagination.Cursor {
			return pagination.Cursor{Key: "at:desc", SortValue: s.At(), ID: s.SessionID()}
		})
}

// ListFirstPerMember satisfies [signin.Repository].
func (r *SignInRepository) ListFirstPerMember(ctx context.Context, tenantID tenancy.ID, from, until time.Time) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.FirstSignInPerMember(ctx, db.FirstSignInPerMemberParams{
			TenantID: pgconv.PgUUID(tid), FromAt: pgconv.PgRequiredTimestamp(from), UntilAt: pgconv.PgRequiredTimestamp(until),
		})
		if err != nil {
			return fmt.Errorf("people repo: first sign-ins: %w", err)
		}
		for _, row := range rows {
			out[uuidString(row.MembershipID)] = pgconv.TimeFromPg(row.FirstAt)
		}
		return nil
	})
	return out, err
}
