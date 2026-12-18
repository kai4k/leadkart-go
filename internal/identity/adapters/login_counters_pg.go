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

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// phantomKeyLabel domain-separates the derived key: the server secret signs JWTs
// too, and a key reused as-is across purposes is a different protocol per use.
const phantomKeyLabel = "leadkart/identity/login-phantom-failures/v1"

// This file holds the two anonymous login-path counters, neither with a tenant column and both reached only
// through the sign-in under the platform scope: the phantom counter of an address with no usable account
// ([PhantomLockoutRepository]) and the known browsers' trust and counters ([DeviceCountRepository]).

// PhantomLockoutRepository is the Postgres-backed command.PhantomFailureCounter: the
// failed-login counter for addresses with no usable account (unknown,
// deactivated), with the same thresholds and the same atomic
// statement shape as a real account's counter (sql/phantom_lockout.sql next to
// RegisterPersonFailedLogin). Rows survive restarts and are shared by every
// replica, and concurrent attempts are serialised by the row lock exactly as for
// a real account.
//
// The key is the address's [email.Pseudonymizer] stand-in under phantomKeyLabel:
// HMAC-SHA-256(derived key, canonical email), the derived key being
// HMAC-SHA-256(serverSecret, label). An attacker who can read the table learns no
// address and cannot test a guess without the server secret, and no plain or
// unsalted hash of a non-user's email is ever stored.
type PhantomLockoutRepository struct {
	pool  *pgxpool.Pool
	tx    *pg.Transactor
	q     *db.Queries
	pseud email.Pseudonymizer
}

// NewPhantomLockoutRepository wires the repository. serverSecret must be a
// server-only secret (the JWT signing key in production wiring); it is never
// stored and rotating it just restarts the counters.
func NewPhantomLockoutRepository(pool *pgxpool.Pool, tx *pg.Transactor, serverSecret []byte) *PhantomLockoutRepository {
	if len(serverSecret) == 0 {
		panic("adapters: NewPhantomLockoutRepository serverSecret required")
	}
	return &PhantomLockoutRepository{pool: pool, tx: tx, q: db.New(pool), pseud: email.NewPseudonymizer(serverSecret, phantomKeyLabel)}
}

// rowKey is the table key of an address: its stand-in.
func (r *PhantomLockoutRepository) rowKey(e email.Address) []byte { return r.pseud.Of(e) }

// RegisterFailure implements command.PhantomFailureCounter: one atomic upsert counts the
// attempt and applies the lock policy, and the answer is read from the row it
// wrote.
func (r *PhantomLockoutRepository) RegisterFailure(ctx context.Context, e email.Address, policy login.LockoutPolicy, now time.Time) (person.LockoutOutcome, error) {
	var out person.LockoutOutcome
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).RegisterPhantomLoginFailure(ctx, db.RegisterPhantomLoginFailureParams{
			Key:        r.rowKey(e),
			Now:        pgconv.PgRequiredTimestamp(now),
			WindowSecs: policy.Window.Seconds(),
			MaxFailed:  int32(policy.MaxFailures), //nolint:gosec // a policy knob, small
			LockSecs:   policy.LockFor.Seconds(),
		})
		if err != nil {
			return fmt.Errorf("phantom lockout: register: %w", err)
		}
		out = person.LockoutOutcome{
			FailedCount: int(row.FailedCount),
			LockedUntil: pgconv.TimeFromPg(row.LockedUntil),
		}
		return nil
	})
	return out, err
}

// PurgeExpired deletes up to batch rows whose window and lock have both passed
// and returns how many. The purge job calls it until a batch comes back short.
func (r *PhantomLockoutRepository) PurgeExpired(ctx context.Context, now time.Time, batch int) (int64, error) {
	var n int64
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		got, err := r.q.WithTx(tx).PurgePhantomLoginFailures(ctx, db.PurgePhantomLoginFailuresParams{
			WindowCutoff: pgconv.PgRequiredTimestamp(now.Add(-person.LockoutWindow)),
			Now:          pgconv.PgRequiredTimestamp(now),
			BatchSize:    int32(batch), //nolint:gosec // bounded by the caller's constant
		})
		if err != nil {
			return fmt.Errorf("phantom lockout: purge: %w", err)
		}
		n = got
		return nil
	})
	return n, err
}

func (r *PhantomLockoutRepository) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

// DeviceCountRepository is the Postgres-backed [login.DeviceCountProvider]: the failed-password counters of
// known browsers, one row of identity.login_device_failures per (login, browser) (ADR 0079 amendment,
// OWASP device cookie). Each statement is the login's own counter's (logins.sql) over those rows, in
// the same shape and under the same rule ([login.Counter]; TestDeviceCounts_MatchTheAggregatePolicy
// pins them), so a known browser counts, locks and clears exactly as a login does, apart from it.
//
// A browser's rows are keyed by the keyed digest of its device id ([login.DeviceDigest]), never the id.
type DeviceCountRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewDeviceCountRepository wires the repository against a pool + transactor.
func NewDeviceCountRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DeviceCountRepository {
	return &DeviceCountRepository{tx: tx, q: db.New(pool)}
}

var _ login.DeviceCountProvider = (*DeviceCountRepository)(nil)

// On is the counter of the browser d.
func (r *DeviceCountRepository) On(d login.DeviceDigest) login.AttemptCounter {
	return deviceCounter{r: r, key: d[:]}
}

// PurgeExpired deletes up to batch rows whose window and lock have both passed and returns how many; the
// login purge job calls it until a batch comes back short.
func (r *DeviceCountRepository) PurgeExpired(ctx context.Context, now time.Time, batch int) (int64, error) {
	var n int64
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		got, err := r.q.WithTx(tx).PurgeLoginDeviceFailures(ctx, db.PurgeLoginDeviceFailuresParams{
			WindowCutoff: pgconv.PgRequiredTimestamp(now.Add(-person.LockoutWindow)),
			Now:          pgconv.PgRequiredTimestamp(now),
			BatchSize:    int32(batch), //nolint:gosec // bounded by the caller's constant
		})
		if err != nil {
			return fmt.Errorf("device counts: purge: %w", err)
		}
		n = got
		return nil
	})
	return n, err
}

func (r *DeviceCountRepository) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

// deviceCounter is [login.AttemptCounter] over one browser's rows.
type deviceCounter struct {
	r   *DeviceCountRepository
	key []byte
}

// UpdateByIDsOnFailedLogins satisfies [login.AttemptCounter]: the rows of the browser for each login
// are written if missing, then counted in ONE atomic statement, in one transaction (the ambient one
// when there is one).
func (c deviceCounter) UpdateByIDsOnFailedLogins(ctx context.Context, ids []membership.ID, p login.LockoutPolicy, now time.Time) (map[membership.ID]person.LockoutOutcome, error) {
	uids := parseMembershipIDs(ids)
	out := make(map[membership.ID]person.LockoutOutcome, len(uids))
	if len(uids) == 0 {
		return out, nil
	}
	err := c.r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := c.r.q.WithTx(tx)
		if err := q.EnsureLoginDeviceRows(ctx, db.EnsureLoginDeviceRowsParams{DeviceKey: c.key, MembershipIds: uids}); err != nil {
			return fmt.Errorf("device counts: ensure rows: %w", err)
		}
		rows, err := q.RegisterLoginDeviceFailures(ctx, db.RegisterLoginDeviceFailuresParams{
			MembershipIds: uids,
			DeviceKey:     c.key,
			Now:           pgconv.PgRequiredTimestamp(now),
			WindowSecs:    p.Window.Seconds(),
			MaxFailed:     int32(p.MaxFailures), //nolint:gosec // a policy knob, small
			LockSecs:      p.LockFor.Seconds(),
		})
		if err != nil {
			return fmt.Errorf("device counts: register failed logins: %w", err)
		}
		for _, row := range rows {
			out[membership.ID(pgconv.UUIDFromPg(row.MembershipID).String())] = lockoutOutcomeOf(
				row.FailedCount, row.LockedUntil, row.PrevFailedCount, row.PrevLastFailedAt, row.PrevLockedUntil, now)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByIDOnSuccessfulLogin satisfies [login.AttemptCounter]: the browser's counter on the login is
// cleared unless a lock other than ownLock is in force. No row (nothing was counted) is cleared. A
// browser's counter records no event.
func (c deviceCounter) UpdateByIDOnSuccessfulLogin(ctx context.Context, id membership.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return person.LockoutClear{}, login.ErrNotFound
	}
	out := person.LockoutClear{Cleared: true}
	err = c.r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := c.r.q.WithTx(tx).RegisterLoginDeviceSuccess(ctx, db.RegisterLoginDeviceSuccessParams{
			MembershipID: pgconv.PgUUID(uid),
			DeviceKey:    c.key,
			Now:          pgconv.PgRequiredTimestamp(now),
			OwnLock:      pgconv.PgTimestamp(ownLock),
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("device counts: register successful login: %w", err)
		case !row.Cleared:
			out = person.LockoutClear{LockedUntil: pgconv.TimeFromPg(row.PrevLockedUntil)}
		}
		return nil
	})
	if err != nil {
		return person.LockoutClear{}, err
	}
	return out, nil
}

// UpdateByIDOnAcceptedElsewhere satisfies [login.AttemptCounter]: the attempt's count on the browser's
// row is undone ([login.Counter.Revert]). No row: nothing to undo.
func (c deviceCounter) UpdateByIDOnAcceptedElsewhere(ctx context.Context, id membership.ID, registered person.LockoutOutcome, at time.Time) error {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return login.ErrNotFound
	}
	ownLock := time.Time{}
	if registered.JustLocked {
		ownLock = registered.LockedUntil
	}
	return c.r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := c.r.q.WithTx(tx).RevertLoginDeviceFailure(ctx, db.RevertLoginDeviceFailureParams{
			MembershipID:    pgconv.PgUUID(uid),
			DeviceKey:       c.key,
			RegisteredCount: int32(registered.FailedCount), //nolint:gosec // bounded by MaxFailedLogins and the window
			At:              pgconv.PgRequiredTimestamp(at),
			OwnLock:         pgconv.PgTimestamp(ownLock),
			PrevCount:       int32(registered.Before.FailedCount), //nolint:gosec // as above
			PrevLastFailed:  pgconv.PgTimestamp(registered.Before.LastFailedAt),
			PrevLocked:      pgconv.PgTimestamp(registered.Before.LockedUntil),
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("device counts: revert failed login: %w", err)
		}
		return nil
	})
}

// AddLockEvents satisfies [login.AttemptCounter]: a known browser's lock is its own, announced to no
// one (the login's lock notice is about the address), so it writes nothing.
func (deviceCounter) AddLockEvents(context.Context, map[membership.ID]person.LockoutOutcome, time.Time) error {
	return nil
}

// parseMembershipIDs is the ids that are UUIDs, as the statements take them.
func parseMembershipIDs(ids []membership.ID) []pgtype.UUID {
	out := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if uid, err := uuid.Parse(id.String()); err == nil {
			out = append(out, pgconv.PgUUID(uid))
		}
	}
	return out
}

// lockoutOutcomeOf is the outcome of an attempt registered at now, from the row the statement wrote
// (count, lock) and the row it found (the Before): the one reading of a registration both counters
// share.
func lockoutOutcomeOf(failed int32, locked pgtype.Timestamptz, prevFailed int32, prevLast, prevLocked pgtype.Timestamptz, now time.Time) person.LockoutOutcome {
	o := person.LockoutOutcome{
		FailedCount: int(failed), LockedUntil: pgconv.TimeFromPg(locked),
		Before: person.LockoutState{FailedCount: int(prevFailed), LastFailedAt: pgconv.TimeFromPg(prevLast), LockedUntil: pgconv.TimeFromPg(prevLocked)},
	}
	prevActive := prevLocked.Valid && prevLocked.Time.After(now)
	o.JustLocked = o.LockedAt(now) && !prevActive
	return o
}

// Trusted satisfies [login.DeviceCountProvider]: the password epoch the browser d is trusted at on each of
// ids it is trusted on. A plain read, in the ambient transaction when there is one.
func (r *DeviceCountRepository) Trusted(ctx context.Context, d login.DeviceDigest, ids []membership.ID, now time.Time) (map[membership.ID]time.Time, error) {
	uids := parseMembershipIDs(ids)
	out := make(map[membership.ID]time.Time, len(uids))
	if len(uids) == 0 {
		return out, nil
	}
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLoginDeviceTrust(ctx, db.ListLoginDeviceTrustParams{DeviceKey: d[:], MembershipIds: uids, Since: pgconv.PgRequiredTimestamp(now.Add(-login.DeviceTrustTTL))})
		if err != nil {
			return fmt.Errorf("device counts: read trust: %w", err)
		}
		for _, row := range rows {
			out[membership.ID(pgconv.UUIDFromPg(row.MembershipID).String())] = pgconv.TimeFromPg(row.PasswordSetAt)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Trust satisfies [login.DeviceCountProvider]: the browser d is trusted on each login of grants at now,
// renewing a trust it had, in the caller's transaction.
func (r *DeviceCountRepository) Trust(ctx context.Context, d login.DeviceDigest, grants []login.TrustGrant, now time.Time) error {
	ids := make([]pgtype.UUID, 0, len(grants))
	sets := make([]pgtype.Timestamptz, 0, len(grants))
	for _, g := range grants {
		uid, err := uuid.Parse(g.Login.String())
		if err != nil || g.PasswordSetAt.IsZero() {
			continue
		}
		ids = append(ids, pgconv.PgUUID(uid))
		sets = append(sets, pgconv.PgRequiredTimestamp(g.PasswordSetAt))
	}
	if len(ids) == 0 {
		return nil
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).TrustLoginDevice(ctx, db.TrustLoginDeviceParams{
			DeviceKey: d[:], Now: pgconv.PgRequiredTimestamp(now), MembershipIds: ids, PasswordSetAts: sets,
		}); err != nil {
			return fmt.Errorf("device counts: trust: %w", err)
		}
		return nil
	})
}

// DeviceTrustTTL is how long a trust row is kept after its last renewal: the device token's own lifetime.
const DeviceTrustTTL = login.DeviceTrustTTL

// TrustPurger is the purge of trust rows last renewed more than [DeviceTrustTTL] before now, for the login
// purge job ([jobs.PhantomPurger]).
func (r *DeviceCountRepository) TrustPurger() DeviceTrustPurger { return DeviceTrustPurger{r: r} }

// DeviceTrustPurger deletes old trust rows in bounded batches.
type DeviceTrustPurger struct{ r *DeviceCountRepository }

// PurgeExpired deletes up to batch trust rows last renewed before now minus [DeviceTrustTTL] and returns
// how many.
func (p DeviceTrustPurger) PurgeExpired(ctx context.Context, now time.Time, batch int) (int64, error) {
	var n int64
	err := p.r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		got, err := p.r.q.WithTx(tx).PurgeLoginDeviceTrust(ctx, db.PurgeLoginDeviceTrustParams{
			Cutoff:    pgconv.PgRequiredTimestamp(now.Add(-DeviceTrustTTL)),
			BatchSize: int32(batch), //nolint:gosec // bounded by the caller's constant
		})
		if err != nil {
			return fmt.Errorf("device counts: purge trust: %w", err)
		}
		n = got
		return nil
	})
	return n, err
}
