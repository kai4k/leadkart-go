package adapters

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// The indexes that hold one live and one pending factor per person.
const (
	uqMfaFactorsLivePerson    = "uq_mfa_factors_live_person"
	uqMfaFactorsPendingPerson = "uq_mfa_factors_pending_person"
)

// MfaRepositoryPG is the Postgres [mfa.Repository] (identity.mfa_factors, identity.mfa_recovery_codes).
// The TOTP secret arrives sealed by the domain ([mfa.NewFactor]) and is stored and read back sealed:
// no read opens it, so a factor whose key is gone still loads, revokes and resets (review sec1 I2),
// and it never reaches the database in plain, nor a log. Every statement runs under TxScopePlatform (a
// factor is a person's, not a company's; the tables opt out of row security, see their migration); a
// write joins the caller's unit of work when there is one. UpdateByID holds the factor's row lock, so a
// recovery code is spent once and a TOTP step accepted once across replicas.
type MfaRepositoryPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMfaRepositoryPG wires the repository; every dependency is required.
func NewMfaRepositoryPG(pool *pgxpool.Pool, tx *pg.Transactor) *MfaRepositoryPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMfaRepositoryPG pool and tx required")
	}
	return &MfaRepositoryPG{tx: tx, q: db.New(pool)}
}

var _ mfa.Repository = (*MfaRepositoryPG)(nil)

// mfaFactorRow is the shape every factor read returns.
type mfaFactorRow struct {
	ID                   pgtype.UUID
	PersonID             pgtype.UUID
	SecretCiphertext     []byte
	KeyID                string
	EnrolmentChallengeID *string
	CreatedAt            pgtype.Timestamptz
	ConfirmedAt          pgtype.Timestamptz
	LastUsedStep         *int64
	RevokedAt            pgtype.Timestamptz
	RevokeReason         string
	RevokedByPersonID    pgtype.UUID
	CodeLockStreak       int32
}

// Add satisfies [mfa.Repository].
func (r *MfaRepositoryPG) Add(ctx context.Context, f *mfa.Factor) error {
	id, person, err := factorKeys(f)
	if err != nil {
		return err
	}
	revokedBy, err := mfaOptionalUUID("revoked by", f.RevokedBy())
	if err != nil {
		return err
	}
	keyID, sealed := f.SealedSecret()
	step, used := f.LastUsedStep()
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		err := q.AddMfaFactor(ctx, db.AddMfaFactorParams{
			ID: id, PersonID: person, SecretCiphertext: sealed, KeyID: keyID,
			EnrolmentChallengeID: pgconv.ZeroToNil(f.EnrolmentChallengeID()), CreatedAt: pgconv.PgRequiredTimestamp(f.CreatedAt()),
			ConfirmedAt: pgconv.PgTimestamp(f.ConfirmedAt()), LastUsedStep: pgconv.PtrIf(step, used),
			RevokedAt: pgconv.PgTimestamp(f.RevokedAt()), RevokeReason: f.RevokeReason(), RevokedByPersonID: revokedBy,
			CodeLockStreak: int32(min(f.CodeLockStreak(), maxLockStreak)), //nolint:gosec // bounded just above
		})
		if err := slotViolation(err); err != nil {
			return err
		}
		return r.writeCodes(ctx, q, id, nil, f.RecoveryCodes())
	})
}

// maxLockStreak bounds the stored streak (the lock it doubles is capped long before).
const maxLockStreak = 1 << 16

// slotViolation maps the one-live and one-pending indexes to their domain errors.
func slotViolation(err error) error {
	switch {
	case err == nil:
		return nil
	case isUniqueViolationOf(err, uqMfaFactorsLivePerson):
		return mfa.ErrLiveFactorExists
	case isUniqueViolationOf(err, uqMfaFactorsPendingPerson):
		return mfa.ErrPendingFactorExists
	}
	return fmt.Errorf("mfa repository: write: %w", err)
}

// UpdateByID satisfies [mfa.Repository].
func (r *MfaRepositoryPG) UpdateByID(ctx context.Context, id string, fn func(*mfa.Factor) (bool, error)) error {
	key, err := pgconv.ParseUUID("factor id", id)
	if err != nil {
		return mfa.ErrFactorNotFound
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetMfaFactorForUpdate(ctx, key)
		if errors.Is(err, pgx.ErrNoRows) {
			return mfa.ErrFactorNotFound
		}
		if err != nil {
			return fmt.Errorf("mfa repository: lock: %w", err)
		}
		f, err := r.hydrate(ctx, q, mfaFactorRow(row))
		if err != nil {
			return err
		}
		before := f.RecoveryCodes()
		write, err := fn(f)
		if err != nil || !write {
			return err
		}
		revokedBy, err := mfaOptionalUUID("revoked by", f.RevokedBy())
		if err != nil {
			return err
		}
		keyID, sealed := f.SealedSecret()
		step, used := f.LastUsedStep()
		_, err = q.UpdateMfaFactor(ctx, db.UpdateMfaFactorParams{
			ID: key, SecretCiphertext: sealed, KeyID: keyID, ConfirmedAt: pgconv.PgTimestamp(f.ConfirmedAt()),
			LastUsedStep: pgconv.PtrIf(step, used), RevokedAt: pgconv.PgTimestamp(f.RevokedAt()), RevokeReason: f.RevokeReason(),
			RevokedByPersonID: revokedBy, CodeLockStreak: int32(min(f.CodeLockStreak(), maxLockStreak)), //nolint:gosec // bounded just above
		})
		if err := slotViolation(err); err != nil {
			return err
		}
		return r.writeCodes(ctx, q, key, before, f.RecoveryCodes())
	})
}

// GetLive satisfies [mfa.Repository].
func (r *MfaRepositoryPG) GetLive(ctx context.Context, personID string) (*mfa.Factor, error) {
	return r.getByPerson(ctx, personID, func(ctx context.Context, q *db.Queries, p pgtype.UUID) (mfaFactorRow, error) {
		row, err := q.GetLiveMfaFactorByPerson(ctx, p)
		return mfaFactorRow(row), err
	})
}

// GetPending satisfies [mfa.Repository].
func (r *MfaRepositoryPG) GetPending(ctx context.Context, personID string) (*mfa.Factor, error) {
	return r.getByPerson(ctx, personID, func(ctx context.Context, q *db.Queries, p pgtype.UUID) (mfaFactorRow, error) {
		row, err := q.GetPendingMfaFactorByPerson(ctx, p)
		return mfaFactorRow(row), err
	})
}

func (r *MfaRepositoryPG) getByPerson(ctx context.Context, personID string,
	read func(context.Context, *db.Queries, pgtype.UUID) (mfaFactorRow, error),
) (*mfa.Factor, error) {
	person, err := pgconv.ParseUUID("person id", personID)
	if err != nil {
		return nil, mfa.ErrFactorNotFound
	}
	var out *mfa.Factor
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := read(ctx, q, person)
		if errors.Is(err, pgx.ErrNoRows) {
			return mfa.ErrFactorNotFound
		}
		if err != nil {
			return fmt.Errorf("mfa repository: get: %w", err)
		}
		out, err = r.hydrate(ctx, q, row)
		return err
	})
	return out, err
}

// GetForChallenge satisfies [mfa.Repository]: the person's pending factor, when that challenge enrolled it.
func (r *MfaRepositoryPG) GetForChallenge(ctx context.Context, personID, challengeID string) (*mfa.Factor, error) {
	f, err := r.GetPending(ctx, personID)
	if err != nil {
		return nil, err
	}
	if challengeID == "" || f.EnrolmentChallengeID() != challengeID {
		return nil, mfa.ErrFactorNotFound
	}
	return f, nil
}

// ListIDsSealedOutside is every unrevoked factor (live or pending) that a key other than frontKeyID
// sealed: what cmd/mfa-keys reseal moves under the front key (review sec1 I2).
func (r *MfaRepositoryPG) ListIDsSealedOutside(ctx context.Context, frontKeyID string) ([]string, error) {
	var out []string
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListMfaFactorIDsSealedOutside(ctx, frontKeyID)
		if err != nil {
			return fmt.Errorf("mfa repository: list sealed outside: %w", err)
		}
		for _, id := range rows {
			out = append(out, pgconv.UUIDFromPg(id).String())
		}
		return nil
	})
	return out, err
}

// MfaKeyUse is what one MFA key still answers for: the unrevoked factors it seals and the live
// recovery codes it made. A key retires only when both are zero.
type MfaKeyUse struct {
	Factors, RecoveryCodes int64
}

// CountByKey is the use of every key that still seals an unrevoked factor or made a live code.
func (r *MfaRepositoryPG) CountByKey(ctx context.Context) (map[string]MfaKeyUse, error) {
	out := map[string]MfaKeyUse{}
	err := r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		factors, err := q.CountUnrevokedMfaFactorsByKey(ctx)
		if err != nil {
			return fmt.Errorf("mfa repository: count factors by key: %w", err)
		}
		for _, f := range factors {
			u := out[f.KeyID]
			u.Factors = f.Factors
			out[f.KeyID] = u
		}
		codes, err := q.CountLiveMfaRecoveryCodesByKey(ctx)
		if err != nil {
			return fmt.Errorf("mfa repository: count codes by key: %w", err)
		}
		for _, c := range codes {
			u := out[c.KeyID]
			u.RecoveryCodes = c.Codes
			out[c.KeyID] = u
		}
		return nil
	})
	return out, err
}

// hydrate loads the live codes; the secret stays sealed.
func (r *MfaRepositoryPG) hydrate(ctx context.Context, q *db.Queries, row mfaFactorRow) (*mfa.Factor, error) {
	rows, err := q.ListLiveMfaRecoveryCodes(ctx, row.ID)
	if err != nil {
		return nil, fmt.Errorf("mfa repository: codes: %w", err)
	}
	codes := make([]mfa.RecoveryCode, 0, len(rows))
	for _, c := range rows {
		codes = append(codes, mfa.UnmarshalRecoveryCodeFromDB(c.KeyID, c.CodeHmac, pgconv.TimeFromPg(c.CreatedAt), time.Time{}, time.Time{}))
	}
	rec := mfa.FactorRecord{
		ID: pgconv.UUIDFromPg(row.ID).String(), PersonID: pgconv.UUIDFromPg(row.PersonID).String(),
		KeyID: row.KeyID, SealedSecret: row.SecretCiphertext,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), ConfirmedAt: pgconv.TimeFromPg(row.ConfirmedAt),
		StepUsed: row.LastUsedStep != nil, RevokedAt: pgconv.TimeFromPg(row.RevokedAt), RevokeReason: row.RevokeReason,
		CodeLockStreak: int(row.CodeLockStreak), Codes: codes,
	}
	if row.EnrolmentChallengeID != nil {
		rec.EnrolmentChallengeID = *row.EnrolmentChallengeID
	}
	if row.LastUsedStep != nil {
		rec.LastUsedStep = *row.LastUsedStep
	}
	if row.RevokedByPersonID.Valid {
		rec.RevokedBy = pgconv.UUIDFromPg(row.RevokedByPersonID).String()
	}
	return mfa.UnmarshalFactorFromDB(rec), nil
}

// writeCodes stores what changed between the codes loaded (before) and the codes now: a new code is
// inserted, a loaded code that is no longer live is ended once.
func (r *MfaRepositoryPG) writeCodes(ctx context.Context, q *db.Queries, factor pgtype.UUID, before, now []mfa.RecoveryCode) error {
	loaded := make(map[string]bool, len(before))
	for _, c := range before {
		loaded[codeKey(c)] = true
	}
	for _, c := range now {
		if !loaded[codeKey(c)] {
			if err := q.AddMfaRecoveryCode(ctx, db.AddMfaRecoveryCodeParams{
				FactorID: factor, CodeHmac: c.HMAC(), KeyID: c.KeyID(), CreatedAt: pgconv.PgRequiredTimestamp(c.CreatedAt()),
				UsedAt: pgconv.PgTimestamp(c.UsedAt()), RevokedAt: pgconv.PgTimestamp(c.RevokedAt()),
			}); err != nil {
				return fmt.Errorf("mfa repository: add a recovery code: %w", err)
			}
			continue
		}
		if c.IsLive() {
			continue
		}
		n, err := q.EndMfaRecoveryCode(ctx, db.EndMfaRecoveryCodeParams{
			FactorID: factor, CodeHmac: c.HMAC(), UsedAt: pgconv.PgTimestamp(c.UsedAt()), RevokedAt: pgconv.PgTimestamp(c.RevokedAt()),
		})
		if err != nil {
			return fmt.Errorf("mfa repository: end a recovery code: %w", err)
		}
		if n != 1 {
			return errors.New("mfa repository: a recovery code ended under the factor's lock was already ended")
		}
	}
	return nil
}

func codeKey(c mfa.RecoveryCode) string { return c.KeyID() + ":" + hex.EncodeToString(c.HMAC()) }

func factorKeys(f *mfa.Factor) (id, person pgtype.UUID, err error) {
	if id, err = pgconv.ParseUUID("factor id", f.ID()); err != nil {
		return id, person, fmt.Errorf("mfa repository: %w", err)
	}
	if person, err = pgconv.ParseUUID("person id", f.PersonID()); err != nil {
		return id, person, fmt.Errorf("mfa repository: %w", err)
	}
	return id, person, nil
}

func mfaOptionalUUID(what, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	u, err := pgconv.ParseUUID(what, s)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("mfa repository: %w", err)
	}
	return u, nil
}

func (r *MfaRepositoryPG) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

// GuardEvictionHook is the [mfa.LivenessHook] that drops the person's cached session guard once the
// transaction of the factor write commits (round 3, M-F): the guard carries "holds a second factor", which
// the write just changed. Best-effort like every eviction (the cache TTL bounds a failure); outside a
// transaction it runs at once.
func GuardEvictionHook(guards person.StampEvictor) mfa.LivenessHook {
	if guards == nil {
		panic("adapters: GuardEvictionHook needs the guard cache")
	}
	return func(ctx context.Context, personID string) {
		pg.OnCommit(ctx, func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := guards.Invalidate(ctx, person.ID(personID)); err != nil {
				slog.ErrorContext(ctx, "session guard not evicted after a second-factor change", "err", err)
			}
		})
	}
}
