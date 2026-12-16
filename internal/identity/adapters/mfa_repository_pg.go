package adapters

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// uqMfaFactorsLivePerson is the index that holds one live factor per person.
const uqMfaFactorsLivePerson = "uq_mfa_factors_live_person"

// MfaRepositoryPG is the Postgres [mfa.Repository] (identity.mfa_factors, identity.mfa_recovery_codes).
// The TOTP secret is sealed by the [mfa.SecretBox] on write and opened on read: it never reaches the
// database in plain, nor a log. Every statement runs under TxScopePlatform (a factor is a person's,
// not a company's; the tables opt out of row security, see their migration); a write joins the
// caller's unit of work when there is one. UpdateByID holds the factor's row lock, so a recovery code
// is spent once and a TOTP step accepted once across replicas.
type MfaRepositoryPG struct {
	tx  *pg.Transactor
	q   *db.Queries
	box mfa.SecretBox
}

// NewMfaRepositoryPG wires the repository; every dependency is required.
func NewMfaRepositoryPG(pool *pgxpool.Pool, tx *pg.Transactor, box mfa.SecretBox) *MfaRepositoryPG {
	if pool == nil || tx == nil || box == nil {
		panic("adapters: NewMfaRepositoryPG pool, tx and box required")
	}
	return &MfaRepositoryPG{tx: tx, q: db.New(pool), box: box}
}

var _ mfa.Repository = (*MfaRepositoryPG)(nil)

// mfaFactorRow is the shape both factor reads return.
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
}

// Add satisfies [mfa.Repository].
func (r *MfaRepositoryPG) Add(ctx context.Context, f *mfa.Factor) error {
	id, person, err := factorKeys(f)
	if err != nil {
		return err
	}
	keyID, sealed, err := r.box.Seal(f.Secret())
	if err != nil {
		return fmt.Errorf("mfa repository: seal: %w", err)
	}
	revokedBy, err := mfaOptionalUUID("revoked by", f.RevokedBy())
	if err != nil {
		return err
	}
	step, used := f.LastUsedStep()
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		err := q.AddMfaFactor(ctx, db.AddMfaFactorParams{
			ID: id, PersonID: person, SecretCiphertext: sealed, KeyID: keyID,
			EnrolmentChallengeID: pgconv.ZeroToNil(f.EnrolmentChallengeID()), CreatedAt: pgconv.PgRequiredTimestamp(f.CreatedAt()),
			ConfirmedAt: pgconv.PgTimestamp(f.ConfirmedAt()), LastUsedStep: pgconv.PtrIf(step, used),
			RevokedAt: pgconv.PgTimestamp(f.RevokedAt()), RevokeReason: f.RevokeReason(), RevokedByPersonID: revokedBy,
		})
		if isUniqueViolationOf(err, uqMfaFactorsLivePerson) {
			return mfa.ErrLiveFactorExists
		}
		if err != nil {
			return fmt.Errorf("mfa repository: add: %w", err)
		}
		return r.writeCodes(ctx, q, id, nil, f.RecoveryCodes())
	})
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
		step, used := f.LastUsedStep()
		if _, err := q.UpdateMfaFactor(ctx, db.UpdateMfaFactorParams{
			ID: key, ConfirmedAt: pgconv.PgTimestamp(f.ConfirmedAt()), LastUsedStep: pgconv.PtrIf(step, used),
			RevokedAt: pgconv.PgTimestamp(f.RevokedAt()), RevokeReason: f.RevokeReason(), RevokedByPersonID: revokedBy,
		}); err != nil {
			return fmt.Errorf("mfa repository: update: %w", err)
		}
		return r.writeCodes(ctx, q, key, before, f.RecoveryCodes())
	})
}

// GetLive satisfies [mfa.Repository].
func (r *MfaRepositoryPG) GetLive(ctx context.Context, personID string) (*mfa.Factor, error) {
	person, err := pgconv.ParseUUID("person id", personID)
	if err != nil {
		return nil, mfa.ErrFactorNotFound
	}
	var out *mfa.Factor
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetLiveMfaFactorByPerson(ctx, person)
		if errors.Is(err, pgx.ErrNoRows) {
			return mfa.ErrFactorNotFound
		}
		if err != nil {
			return fmt.Errorf("mfa repository: get live: %w", err)
		}
		out, err = r.hydrate(ctx, q, mfaFactorRow(row))
		return err
	})
	return out, err
}

// GetForChallenge satisfies [mfa.Repository]: the person's live factor, when that challenge enrolled it.
func (r *MfaRepositoryPG) GetForChallenge(ctx context.Context, personID, challengeID string) (*mfa.Factor, error) {
	f, err := r.GetLive(ctx, personID)
	if err != nil {
		return nil, err
	}
	if challengeID == "" || f.EnrolmentChallengeID() != challengeID {
		return nil, mfa.ErrFactorNotFound
	}
	return f, nil
}

// hydrate opens the secret and loads the live codes.
func (r *MfaRepositoryPG) hydrate(ctx context.Context, q *db.Queries, row mfaFactorRow) (*mfa.Factor, error) {
	secret, err := r.box.Open(row.KeyID, row.SecretCiphertext)
	if err != nil {
		return nil, fmt.Errorf("mfa repository: open the secret of factor %s: %w", pgconv.UUIDFromPg(row.ID), err)
	}
	rows, err := q.ListLiveMfaRecoveryCodes(ctx, row.ID)
	if err != nil {
		return nil, fmt.Errorf("mfa repository: codes: %w", err)
	}
	codes := make([]mfa.RecoveryCode, 0, len(rows))
	for _, c := range rows {
		codes = append(codes, mfa.UnmarshalRecoveryCodeFromDB(c.KeyID, c.CodeHmac, pgconv.TimeFromPg(c.CreatedAt), time.Time{}, time.Time{}))
	}
	var challenge string
	if row.EnrolmentChallengeID != nil {
		challenge = *row.EnrolmentChallengeID
	}
	var step int64
	if row.LastUsedStep != nil {
		step = *row.LastUsedStep
	}
	var revokedBy string
	if row.RevokedByPersonID.Valid {
		revokedBy = pgconv.UUIDFromPg(row.RevokedByPersonID).String()
	}
	return mfa.UnmarshalFactorFromDB(pgconv.UUIDFromPg(row.ID).String(), pgconv.UUIDFromPg(row.PersonID).String(), challenge, secret,
		pgconv.TimeFromPg(row.CreatedAt), pgconv.TimeFromPg(row.ConfirmedAt), step, row.LastUsedStep != nil,
		pgconv.TimeFromPg(row.RevokedAt), row.RevokeReason, revokedBy, codes), nil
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
