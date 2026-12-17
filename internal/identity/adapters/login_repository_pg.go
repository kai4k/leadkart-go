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
			FailedLoginCount:           int32(l.FailedLoginCount()), //nolint:gosec // bounded by MaxFailedLogins (=10)
			LockedUntil:                pgconv.PgTimestamp(l.LockedUntil()),
			LastFailedLoginAt:          pgconv.PgTimestamp(l.LastFailedLoginAt()),
			PasswordSetAt:              pgconv.PgTimestamp(l.PasswordSetAt()),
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

// GetSessionGuard satisfies [PersonStampReader]: the person's current session in each company and
// the stamp of their login there ("" when the person may not sign in, deactivated or globally
// suspended, or the membership has no login any more), read in a platform-scoped transaction. A
// person who is gone is [person.ErrNotFound].
func (r *LoginRepository) GetSessionGuard(ctx context.Context, id person.ID) (SessionGuard, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return SessionGuard{}, person.ErrNotFound
	}
	out := SessionGuard{Sessions: map[string]string{}}
	err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).GetSessionGuard(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return fmt.Errorf("login repo: session guard: %w", err)
		}
		if len(rows) == 0 {
			return person.ErrNotFound
		}
		out.SecondFactor = rows[0].HoldsSecondFactor
		for _, row := range rows {
			if !row.SessionID.Valid {
				continue
			}
			stamp := ""
			if row.IsActive && !row.IsGloballySuspended && row.SecurityStamp.Valid {
				stamp = pgconv.UUIDFromPg(row.SecurityStamp).String()
			}
			out.Sessions[pgconv.UUIDFromPg(row.SessionID).String()] = stamp
		}
		return nil
	})
	if err != nil {
		return SessionGuard{}, err
	}
	return out, nil
}

// UpdateByIDsOnFailedLogins satisfies [login.Repository]: one atomic statement counts the attempt on
// each login (see sql/logins.sql), in a platform-scoped transaction of its own (or the ambient
// one). The policy p is built by the domain ([login.StandardLockoutPolicy]) and the statement takes
// nothing else, so Go and SQL cannot drift apart (TestLockout_SQLMatchesTheAggregatePolicy
// replays sequences through both, over several policies). It records no event: a lock is announced
// once the attempt's outcome is known ([LoginRepository.AddLockEvents]).
func (r *LoginRepository) UpdateByIDsOnFailedLogins(ctx context.Context, ids []membership.ID, p login.LockoutPolicy, now time.Time) (map[membership.ID]person.LockoutOutcome, error) {
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if uid, err := uuid.Parse(id.String()); err == nil {
			uids = append(uids, pgconv.PgUUID(uid))
		}
	}
	out := make(map[membership.ID]person.LockoutOutcome, len(uids))
	if len(uids) == 0 {
		return out, nil
	}
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).RegisterLoginFailedLogins(ctx, db.RegisterLoginFailedLoginsParams{
			MembershipIds: uids,
			Now:           pgconv.PgRequiredTimestamp(now),
			WindowSecs:    p.Window.Seconds(),
			MaxFailed:     int32(p.MaxFailures), //nolint:gosec // a policy knob, small
			LockSecs:      p.LockFor.Seconds(),
		})
		if err != nil {
			return fmt.Errorf("login repo: register failed logins: %w", err)
		}
		for _, row := range rows {
			o := person.LockoutOutcome{FailedCount: int(row.FailedLoginCount), LockedUntil: pgconv.TimeFromPg(row.LockedUntil),
				Before: person.LockoutState{FailedCount: int(row.PrevFailedCount), LastFailedAt: pgconv.TimeFromPg(row.PrevLastFailedAt), LockedUntil: pgconv.TimeFromPg(row.PrevLockedUntil)}}
			prevActive := row.PrevLockedUntil.Valid && row.PrevLockedUntil.Time.After(now)
			o.JustLocked = o.LockedAt(now) && !prevActive
			out[membership.ID(pgconv.UUIDFromPg(row.MembershipID).String())] = o
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByIDOnSuccessfulLogin satisfies [login.Repository]: one conditional statement (see
// sql/logins.sql) clears the login's counter unless a lock other than ownLock is in force.
func (r *LoginRepository) UpdateByIDOnSuccessfulLogin(ctx context.Context, id membership.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return person.LockoutClear{}, login.ErrNotFound
	}
	var out person.LockoutClear
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).RegisterLoginSuccessfulLogin(ctx, db.RegisterLoginSuccessfulLoginParams{
			MembershipID: pgconv.PgUUID(uid),
			Now:          pgconv.PgRequiredTimestamp(now),
			OwnLock:      pgconv.PgTimestamp(ownLock),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return login.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("login repo: register successful login: %w", err)
		}
		if !row.Cleared {
			out = person.LockoutClear{LockedUntil: pgconv.TimeFromPg(row.PrevLockedUntil)}
			return nil
		}
		out = person.LockoutClear{Cleared: true}
		// The attempt registered itself (count 1) before it was verified; anything beyond that,
		// or a lock that has expired, is a real unlock.
		if row.PrevFailedCount <= 1 && !row.PrevLockedUntil.Valid {
			return nil
		}
		owner := ownerFromPg(pgconv.PgUUID(uid), row.PersonID, row.TenantID)
		return writeLoginEvent(ctx, tx, owner, login.AccountUnlockedEvent{Owner: owner, At: now.UTC()})
	})
	if err != nil {
		return person.LockoutClear{}, err
	}
	return out, nil
}

// UpdateByIDOnAcceptedElsewhere satisfies [login.Repository]: one atomic statement (see
// sql/logins.sql) undoes the attempt's count on the login; a lock it lifts was never announced,
// so nothing is recorded.
func (r *LoginRepository) UpdateByIDOnAcceptedElsewhere(ctx context.Context, id membership.ID, registered person.LockoutOutcome, at time.Time) error {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return login.ErrNotFound
	}
	ownLock := time.Time{}
	if registered.JustLocked {
		ownLock = registered.LockedUntil
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.q.WithTx(tx).RevertLoginFailedLogin(ctx, db.RevertLoginFailedLoginParams{
			MembershipID:    pgconv.PgUUID(uid),
			RegisteredCount: int32(registered.FailedCount), //nolint:gosec // bounded by MaxFailedLogins and the window
			At:              pgconv.PgRequiredTimestamp(at),
			OwnLock:         pgconv.PgTimestamp(ownLock),
			PrevCount:       int32(registered.Before.FailedCount), //nolint:gosec // as above
			PrevLastFailed:  pgconv.PgTimestamp(registered.Before.LastFailedAt),
			PrevLocked:      pgconv.PgTimestamp(registered.Before.LockedUntil),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return login.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("login repo: revert failed login: %w", err)
		}
		return nil
	})
}

// AddLockEvents satisfies [login.Repository]: [login.AccountLockedEvent] for each login the
// attempt locked (outcome JustLocked) whose lock still stands and was not announced yet, under its
// company, in the ambient transaction or one of its own. One statement (AnnounceLoginLocks, see
// sql/logins.sql) checks and records each announcement, so a lock lifted since is never announced
// and a second call for the same lock writes nothing.
func (r *LoginRepository) AddLockEvents(ctx context.Context, outs map[membership.ID]person.LockoutOutcome, at time.Time) error {
	var p db.AnnounceLoginLocksParams
	for id, o := range outs {
		if !o.JustLocked {
			continue
		}
		if uid, err := uuid.Parse(id.String()); err == nil {
			p.MembershipIds = append(p.MembershipIds, pgconv.PgUUID(uid))
			p.LockedUntils = append(p.LockedUntils, pgconv.PgRequiredTimestamp(o.LockedUntil))
		}
	}
	if len(p.MembershipIds) == 0 {
		return nil
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).AnnounceLoginLocks(ctx, p)
		if err != nil {
			return fmt.Errorf("login repo: announce locks: %w", err)
		}
		for _, row := range rows {
			owner := ownerFromPg(row.MembershipID, row.PersonID, row.TenantID)
			o := outs[owner.MembershipID]
			ev := login.AccountLockedEvent{Owner: owner, LockedUntil: o.LockedUntil, FailedCount: o.FailedCount, At: at}
			if err := writeLoginEvent(ctx, tx, owner, ev); err != nil {
				return err
			}
		}
		return nil
	})
}

func ownerFromPg(m, p, t pgtype.UUID) login.Owner {
	return login.Owner{
		MembershipID: membership.ID(pgconv.UUIDFromPg(m).String()),
		PersonID:     person.ID(pgconv.UUIDFromPg(p).String()),
		TenantID:     tenant.ID(pgconv.UUIDFromPg(t).String()),
	}
}

// writeLoginEvent maps one login event and writes it to the outbox under the login's company.
func writeLoginEvent(ctx context.Context, tx pgx.Tx, owner login.Owner, ev login.Event) error {
	mapped, err := mapDomainEvents([]any{ev})
	if err != nil {
		return fmt.Errorf("login repo: map events: %w", err)
	}
	tid, err := uuid.Parse(owner.TenantID.String())
	if err != nil {
		return fmt.Errorf("login repo: parse tenant id: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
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
	FailedLoginCount           int32
	LockedUntil                pgtype.Timestamptz
	LastFailedLoginAt          pgtype.Timestamptz
	PasswordSetAt              pgtype.Timestamptz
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
		FailedLoginCount:           int(row.FailedLoginCount),
		LockedUntil:                pgconv.TimeFromPg(row.LockedUntil),
		LastFailedLoginAt:          pgconv.TimeFromPg(row.LastFailedLoginAt),
		PasswordSetAt:              pgconv.TimeFromPg(row.PasswordSetAt),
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
