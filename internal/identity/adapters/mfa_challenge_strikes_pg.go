package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

// MfaChallengeStrikesPG counts the code attempts of each sign-in challenge on its row in
// identity.mfa_challenges (review sec2 M-1): one atomic statement every replica shares, so a challenge
// allows its attempts once in all, not once per process. Spend marks the challenge used inside the
// transaction that opens the session or issues the company choice, so a challenge is used once on
// every path (review sec2 M-8). Rows are kept. Every statement runs under TxScopePlatform; Spend joins
// the caller's unit of work.
type MfaChallengeStrikesPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMfaChallengeStrikesPG wires the counter.
func NewMfaChallengeStrikesPG(pool *pgxpool.Pool, tx *pg.Transactor) *MfaChallengeStrikesPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMfaChallengeStrikesPG pool and tx required")
	}
	return &MfaChallengeStrikesPG{tx: tx, q: db.New(pool)}
}

// Strike counts one code attempt of challenge jti (its person and expiry recorded on the first) and
// answers the count after it and whether the challenge was spent already. It commits on its own: a
// wrong code's attempt stays counted when the session transaction rolls back.
func (s *MfaChallengeStrikesPG) Strike(ctx context.Context, jti, personID string, expiresAt time.Time) (int, bool, error) {
	person, err := pgconv.ParseUUID("person id", personID)
	if err != nil {
		return 0, false, fmt.Errorf("mfa challenge strike: %w", err)
	}
	var row db.StrikeMfaChallengeRow
	err = s.tx.WithinTxPgx(context.WithoutCancel(ctx), pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = s.q.WithTx(tx).StrikeMfaChallenge(ctx, db.StrikeMfaChallengeParams{
			Jti: jti, PersonID: person, ExpiresAt: pgconv.PgRequiredTimestamp(expiresAt),
		})
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("mfa challenge strike: %w", err)
	}
	return int(row.Strikes), row.Spent, nil
}

// Spend marks challenge jti used at now, in the caller's transaction; false when it was spent already
// or never struck.
func (s *MfaChallengeStrikesPG) Spend(ctx context.Context, jti string, now time.Time) (bool, error) {
	var n int64
	run := func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = s.q.WithTx(tx).SpendMfaChallenge(ctx, db.SpendMfaChallengeParams{Jti: jti, SpentAt: pgconv.PgRequiredTimestamp(now)})
		return err
	}
	var err error
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = run(ctx, tx)
	} else {
		err = s.tx.WithinTxPgx(ctx, pg.TxScopePlatform, run)
	}
	if err != nil {
		return false, fmt.Errorf("mfa challenge spend: %w", err)
	}
	return n == 1, nil
}
