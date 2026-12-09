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
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LoginRepository is the pgx/sqlc-backed [login.Repository] (ADR 0079 amendment, 2026-12-09: a
// login is (company, email), one row of identity.membership_logins per membership). The table is
// not RLS-scoped (the anonymous sign-in and refresh read it across tenants), but every read joins
// the membership (RLS): a read outside a transaction runs under the platform scope; a write
// outside one runs under the owner's tenant (pg.TxScopeTenant through WithinTxPgxTenant, the
// tenant taken from the [login.Owner] it is given, never from ctx).
type LoginRepository struct {
	tx     *pg.Transactor
	q      *db.Queries
	stamps person.StampEvictor
}

// NewLoginRepository wires the repository against a pool + transactor.
func NewLoginRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LoginRepository {
	return &LoginRepository{tx: tx, q: db.New(pool)}
}

// WithStampEvictor makes every committed write that rotates a login's stamp evict the cached
// session guard of its person, right after the commit, in this process. Optional: the outbox
// subscriber does the same from the worker.
func (r *LoginRepository) WithStampEvictor(e person.StampEvictor) *LoginRepository {
	r.stamps = e
	return r
}

var _ login.Repository = (*LoginRepository)(nil)

// runInTx joins an ambient UoW tx when present, else opens a platform-scoped tx (a read).
func (r *LoginRepository) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

// GetByID satisfies [login.Repository]: a plain read, on the ambient transaction when there is one.
func (r *LoginRepository) GetByID(ctx context.Context, id membership.ID) (*login.Login, error) {
	return r.get(ctx, id, func(q *db.Queries, uid pgtype.UUID) (loginRow, error) {
		row, err := q.GetMembershipLogin(ctx, uid)
		return loginRow(row), err
	})
}

// GetByIDForShare satisfies [login.Repository]: the row read under a SHARE lock (the session
// step's re-read; a password write that is committing is waited for).
func (r *LoginRepository) GetByIDForShare(ctx context.Context, id membership.ID) (*login.Login, error) {
	return r.get(ctx, id, func(q *db.Queries, uid pgtype.UUID) (loginRow, error) {
		row, err := q.GetMembershipLoginForShare(ctx, uid)
		return loginRow(row), err
	})
}

func (r *LoginRepository) get(ctx context.Context, id membership.ID, read func(*db.Queries, pgtype.UUID) (loginRow, error)) (*login.Login, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, login.ErrNotFound
	}
	var out *login.Login
	err = r.runInTx(ctx, func(_ context.Context, tx pgx.Tx) error {
		row, err := read(r.q.WithTx(tx), pgconv.PgUUID(uid))
		if errors.Is(err, pgx.ErrNoRows) {
			return login.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("login repo: get: %w", err)
		}
		out, err = rowToLogin(row)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID satisfies [login.Repository]. TDL UpdateFn pattern: the row is created first when
// the membership has none (a fresh stamp, no password; nothing when the membership is gone), then
// loaded FOR NO KEY UPDATE with the
// membership's owner; a membership that is gone or no longer owner's is [login.ErrNotFound].
// (true, nil) persists the row and drains the events to the outbox; a rotated stamp evicts the
// person's cached session guard after the commit.
func (r *LoginRepository) UpdateByID(ctx context.Context, owner login.Owner, updateFn func(*login.Login) (bool, error)) error {
	uid, err := uuid.Parse(owner.MembershipID.String())
	if err != nil {
		return login.ErrNotFound
	}
	update := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		now := time.Now().UTC()
		fresh, err := stampToPg(person.NewSecurityStamp())
		if err != nil {
			return err
		}
		err = q.InsertMembershipLoginIfMissing(ctx, db.InsertMembershipLoginIfMissingParams{
			SecurityStamp: fresh,
			Now:           pgconv.PgRequiredTimestamp(now),
			MembershipID:  pgconv.PgUUID(uid),
		})
		if err != nil {
			return fmt.Errorf("login repo: create: %w", err)
		}
		row, err := q.GetMembershipLoginForUpdate(ctx, pgconv.PgUUID(uid))
		if errors.Is(err, pgx.ErrNoRows) {
			return login.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("login repo: load: %w", err)
		}
		l, err := rowToLogin(loginRow(row))
		if err != nil {
			return err
		}
		if l.Owner() != owner {
			return login.ErrNotFound
		}
		stampBefore := l.SecurityStamp()
		persist, err := updateFn(l)
		if err != nil || !persist {
			return err
		}
		stamp, err := stampToPg(l.SecurityStamp())
		if err != nil {
			return err
		}
		if err := q.UpdateMembershipLogin(ctx, db.UpdateMembershipLoginParams{
			PasswordHash:               hashToPg(l.PasswordHash()),
			SecurityStamp:              stamp,
			MustChangePassword:         l.MustChangePassword(),
			TemporaryPasswordExpiresAt: pgconv.PgTimestamp(l.TemporaryPasswordExpiresAt()),
			Now:                        pgconv.PgRequiredTimestamp(now),
			MembershipID:               pgconv.PgUUID(uid),
		}); err != nil {
			return fmt.Errorf("login repo: update: %w", err)
		}
		if l.SecurityStamp() != stampBefore {
			r.evictOnCommit(ctx, owner.PersonID)
		}
		return drainLoginEvents(ctx, tx, l)
	}
	// Join the ambient unit of work; else a transaction scoped to the login's tenant.
	if tx, ok := pg.TxFromContext(ctx); ok {
		return update(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, owner.TenantID.String(), update)
}

// GetSessionGuard satisfies [PersonStampReader]: the person's current session and the stamp of
// its membership's login, "" when the person may not sign in (deactivated, globally suspended),
// read in a platform-scoped transaction. A person who is gone is [person.ErrNotFound].
func (r *LoginRepository) GetSessionGuard(ctx context.Context, id person.ID) (SessionGuard, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return SessionGuard{}, person.ErrNotFound
	}
	var out SessionGuard
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetSessionGuard(ctx, pgconv.PgUUID(uid))
		if errors.Is(err, pgx.ErrNoRows) {
			return person.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("login repo: session guard: %w", err)
		}
		out.Session = sessionFromPg(row.CurrentSessionID).String()
		if row.IsActive && !row.IsGloballySuspended && row.SecurityStamp.Valid {
			out.Stamp = pgconv.UUIDFromPg(row.SecurityStamp).String()
		}
		return nil
	})
	if err != nil {
		return SessionGuard{}, err
	}
	return out, nil
}

var _ PersonStampReader = (*LoginRepository)(nil)

// evictOnCommit schedules the eviction of the person's cached session guard for after the
// surrounding transaction commits. Best-effort: the TTL and the subscriber bound a failure.
func (r *LoginRepository) evictOnCommit(ctx context.Context, id person.ID) {
	if r.stamps == nil {
		return
	}
	pg.OnCommit(ctx, func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = r.stamps.Invalidate(ctx, id)
	})
}

// loginRow is the one shape of every login read.
type loginRow struct {
	MembershipID               pgtype.UUID
	PersonID                   pgtype.UUID
	TenantID                   pgtype.UUID
	PasswordHash               *string
	SecurityStamp              pgtype.UUID
	MustChangePassword         bool
	TemporaryPasswordExpiresAt pgtype.Timestamptz
}

func rowToLogin(row loginRow) (*login.Login, error) {
	hash, err := hashFromPg(row.PasswordHash)
	if err != nil {
		return nil, err
	}
	stamp, err := person.SecurityStampFromString(pgconv.UUIDFromPg(row.SecurityStamp).String())
	if err != nil {
		return nil, fmt.Errorf("login repo: hydrate security_stamp: %w", err)
	}
	return login.UnmarshalFromDB(login.Snapshot{
		Owner: login.Owner{
			MembershipID: membership.ID(pgconv.UUIDFromPg(row.MembershipID).String()),
			PersonID:     person.ID(pgconv.UUIDFromPg(row.PersonID).String()),
			TenantID:     tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		},
		PasswordHash:               hash,
		SecurityStamp:              stamp,
		MustChangePassword:         row.MustChangePassword,
		TemporaryPasswordExpiresAt: pgconv.TimeFromPg(row.TemporaryPasswordExpiresAt),
	}), nil
}

func stampToPg(s person.SecurityStamp) (pgtype.UUID, error) {
	u, err := uuid.Parse(s.String())
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("login repo: parse security_stamp: %w", err)
	}
	return pgconv.PgUUID(u), nil
}

// drainLoginEvents maps the login's events to V1 integration events and writes them to the
// outbox under the login's tenant.
func drainLoginEvents(ctx context.Context, tx pgx.Tx, l *login.Login) error {
	evs := l.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("login repo: map events: %w", err)
	}
	tid, err := uuid.Parse(l.TenantID().String())
	if err != nil {
		return fmt.Errorf("login repo: parse tenant id: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}
