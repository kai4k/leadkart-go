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

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
)

// expiredSessionBatch bounds one janitor read: the next tick takes the rest.
const expiredSessionBatch = 500

// ImpersonationStorePG is the Postgres [impersonation.Store] (identity.impersonation_sessions): a
// session survives a deploy and is the same on every replica. An end is an UPDATE that sets ended_at
// and end_reason once, guarded by ended_at IS NULL, so of two concurrent ends one wins; the row is
// never deleted (the application role holds no DELETE on it). Every statement runs under
// TxScopePlatform: a session is the platform operator's, not a company's (the table opts out of row
// security, see its migration). A write joins the caller's unit of work when there is one, so a
// session and its start or end event commit together. The clock is now, never the database's.
type ImpersonationStorePG struct {
	tx  *pg.Transactor
	q   *db.Queries
	now func() time.Time
}

// NewImpersonationStorePG wires the store; every dependency is required.
func NewImpersonationStorePG(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time) *ImpersonationStorePG {
	if pool == nil || tx == nil || now == nil {
		panic("adapters: NewImpersonationStorePG pool, tx and now required")
	}
	return &ImpersonationStorePG{tx: tx, q: db.New(pool), now: now}
}

var _ impersonation.Store = (*ImpersonationStorePG)(nil)

// sessionRow is the shape every read and the end return.
type sessionRow struct {
	ID                pgtype.UUID
	OperatorPersonID  pgtype.UUID
	TargetTenantID    pgtype.UUID
	Reason            string
	OperatorSuperUser bool
	CreatedAt         pgtype.Timestamptz
	ExpiresAt         pgtype.Timestamptz
}

func (r sessionRow) session() impersonation.Session {
	return impersonation.UnmarshalSessionFromDB(impersonation.ID(pgconv.UUIDFromPg(r.ID).String()), pgconv.UUIDFromPg(r.OperatorPersonID).String(),
		pgconv.UUIDFromPg(r.TargetTenantID).String(), r.Reason, pgconv.TimeFromPg(r.CreatedAt), pgconv.TimeFromPg(r.ExpiresAt),
		r.OperatorSuperUser)
}

// Add satisfies [impersonation.Store]. A session already held is left as it is.
func (s *ImpersonationStorePG) Add(ctx context.Context, sess impersonation.Session) error {
	id, err := pgconv.ParseUUID("session id", string(sess.ID()))
	if err != nil {
		return fmt.Errorf("impersonation store: add: %w", err)
	}
	operator, err := pgconv.ParseUUID("operator id", sess.OperatorID())
	if err != nil {
		return fmt.Errorf("impersonation store: add: %w", err)
	}
	target, err := pgconv.ParseUUID("target tenant id", sess.TargetTenantID())
	if err != nil {
		return fmt.Errorf("impersonation store: add: %w", err)
	}
	return s.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.q.WithTx(tx).AddImpersonationSession(ctx, db.AddImpersonationSessionParams{
			ID: id, OperatorPersonID: operator, TargetTenantID: target, Reason: sess.Reason(),
			OperatorSuperUser: sess.OperatorIsSuperUser(),
			CreatedAt:         pgconv.PgRequiredTimestamp(sess.CreatedAt()), ExpiresAt: pgconv.PgRequiredTimestamp(sess.ExpiresAt()),
		}); err != nil {
			return fmt.Errorf("impersonation store: add: %w", err)
		}
		return nil
	})
}

// GetByID satisfies [impersonation.Store]: [impersonation.ErrSessionNotFound] for a missing, ended or
// expired session, and for an id that is not a uuid.
func (s *ImpersonationStorePG) GetByID(ctx context.Context, id impersonation.ID) (impersonation.Session, error) {
	key, ok := sessionKey(string(id))
	if !ok {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	var out impersonation.Session
	err := s.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.q.WithTx(tx).GetLiveImpersonationSession(ctx, db.GetLiveImpersonationSessionParams{
			ID: key, Now: pgconv.PgRequiredTimestamp(s.now()),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return impersonation.ErrSessionNotFound
		}
		if err != nil {
			return fmt.Errorf("impersonation store: get: %w", err)
		}
		out = sessionRow(row).session()
		return nil
	})
	return out, err
}

// Remove satisfies [impersonation.Store]: ends the session (live or expired) for reason and returns
// it, once; [impersonation.ErrSessionNotFound] if it is missing or already ended.
func (s *ImpersonationStorePG) Remove(ctx context.Context, id impersonation.ID, reason impersonation.EndReason) (impersonation.Session, error) {
	key, ok := sessionKey(string(id))
	if !ok {
		return impersonation.Session{}, impersonation.ErrSessionNotFound
	}
	var out impersonation.Session
	err := s.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.q.WithTx(tx).EndImpersonationSession(ctx, db.EndImpersonationSessionParams{
			ID: key, Now: pgconv.PgRequiredTimestamp(s.now()), EndReason: string(reason),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return impersonation.ErrSessionNotFound
		}
		if err != nil {
			return fmt.Errorf("impersonation store: end: %w", err)
		}
		out = sessionRow(row).session()
		return nil
	})
	return out, err
}

// ListByOperator satisfies [impersonation.Store]: the operator's live sessions.
func (s *ImpersonationStorePG) ListByOperator(ctx context.Context, operatorID string) ([]impersonation.Session, error) {
	key, ok := sessionKey(operatorID)
	if !ok {
		return nil, nil
	}
	var out []impersonation.Session
	err := s.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := s.q.WithTx(tx).ListLiveImpersonationSessionsByOperator(ctx, db.ListLiveImpersonationSessionsByOperatorParams{
			OperatorPersonID: key, Now: pgconv.PgRequiredTimestamp(s.now()),
		})
		if err != nil {
			return fmt.Errorf("impersonation store: list by operator: %w", err)
		}
		out = make([]impersonation.Session, 0, len(rows))
		for _, r := range rows {
			out = append(out, sessionRow(r).session())
		}
		return nil
	})
	return out, err
}

// ListExpired satisfies [impersonation.Store]: open sessions past their expiry, oldest first, at most
// expiredSessionBatch of them; the janitor's next tick takes the rest.
func (s *ImpersonationStorePG) ListExpired(ctx context.Context) ([]impersonation.Session, error) {
	var out []impersonation.Session
	err := s.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := s.q.WithTx(tx).ListExpiredImpersonationSessions(ctx, db.ListExpiredImpersonationSessionsParams{
			Now: pgconv.PgRequiredTimestamp(s.now()), RowLimit: expiredSessionBatch,
		})
		if err != nil {
			return fmt.Errorf("impersonation store: list expired: %w", err)
		}
		out = make([]impersonation.Session, 0, len(rows))
		for _, r := range rows {
			out = append(out, sessionRow(r).session())
		}
		return nil
	})
	return out, err
}

// sessionKey is id as a uuid; an id that is not one names no session.
func sessionKey(id string) (pgtype.UUID, bool) {
	u, err := uuid.Parse(id)
	if err != nil {
		return pgtype.UUID{}, false
	}
	return pgconv.PgUUID(u), true
}

func (s *ImpersonationStorePG) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return s.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}
