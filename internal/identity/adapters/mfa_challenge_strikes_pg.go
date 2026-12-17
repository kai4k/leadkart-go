package adapters

import (
	"context"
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

// MfaAttemptLimit is the per-person budget of the MFA routes (config RateLimit.Mfa): PerMinute attempts
// a minute, Burst at once.
type MfaAttemptLimit struct {
	PerMinute float64
	Burst     int
}

// MfaAttemptBudgetPG keeps each person's budget of the MFA routes on their row in
// identity.mfa_attempt_budgets (round 2 item 2): a GCRA spent in one atomic upsert every replica
// shares, so N replicas allow the budget once, not N times. No in-process counter guards a security
// limit. Rows are kept. Every statement runs under TxScopePlatform in a transaction of its own.
type MfaAttemptBudgetPG struct {
	tx                  *pg.Transactor
	q                   *db.Queries
	emission, tolerance time.Duration
}

// NewMfaAttemptBudgetPG wires the budget; the limit must allow at least one attempt.
func NewMfaAttemptBudgetPG(pool *pgxpool.Pool, tx *pg.Transactor, limit MfaAttemptLimit) *MfaAttemptBudgetPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMfaAttemptBudgetPG pool and tx required")
	}
	if limit.PerMinute <= 0 || limit.Burst < 1 {
		panic("adapters: NewMfaAttemptBudgetPG needs a positive rate and a burst of at least one")
	}
	emission := time.Duration(float64(time.Minute) / limit.PerMinute)
	return &MfaAttemptBudgetPG{tx: tx, q: db.New(pool), emission: emission, tolerance: emission * time.Duration(limit.Burst)}
}

// Spend takes one attempt of the person's budget at now; spent, it answers false and the wait until
// the next. It commits on its own (a cancelled request still spends: the attempt was made).
func (b *MfaAttemptBudgetPG) Spend(ctx context.Context, personID string, now time.Time) (bool, time.Duration, error) {
	person, err := pgconv.ParseUUID("person id", personID)
	if err != nil {
		return false, 0, fmt.Errorf("mfa attempt budget: %w", err)
	}
	var (
		allowed bool
		tat     pgtype.Timestamptz
	)
	err = b.tx.WithinTxPgx(context.WithoutCancel(ctx), pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := b.q.WithTx(tx)
		n, err := q.SpendMfaAttempt(ctx, db.SpendMfaAttemptParams{
			PersonID: person, Now: pgconv.PgRequiredTimestamp(now),
			EmissionSecs: b.emission.Seconds(), ToleranceSecs: b.tolerance.Seconds(),
		})
		if err != nil || n == 1 {
			allowed = n == 1
			return err
		}
		// Refused: the row exists (only a held row refuses), and its arrival time says the wait.
		tat, err = q.GetMfaAttemptBudget(ctx, person)
		return err
	})
	if err != nil {
		return false, 0, fmt.Errorf("mfa attempt budget: %w", err)
	}
	if allowed {
		return true, 0, nil
	}
	return false, max(pgconv.TimeFromPg(tat).Add(b.emission-b.tolerance).Sub(now), time.Second), nil
}

// MfaCodeCountsPG keeps each person's wrong second-factor codes and the lock on them on their row in
// identity.mfa_attempt_budgets (round 4), the row [MfaAttemptBudgetPG] spends first: one atomic statement
// counts a code, so every replica and every route shares one count. Every method joins the caller's
// transaction, or runs in one of its own under TxScopePlatform.
type MfaCodeCountsPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMfaCodeCountsPG wires the counts.
func NewMfaCodeCountsPG(pool *pgxpool.Pool, tx *pg.Transactor) *MfaCodeCountsPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMfaCodeCountsPG pool and tx required")
	}
	return &MfaCodeCountsPG{tx: tx, q: db.New(pool)}
}

var _ mfa.CodeCounts = (*MfaCodeCountsPG)(nil)

// run parses the person and runs fn in the ambient transaction, or in one of its own.
func (c *MfaCodeCountsPG) run(ctx context.Context, what, personID string, fn func(ctx context.Context, q *db.Queries, person pgtype.UUID) error) error {
	person, err := pgconv.ParseUUID("person id", personID)
	if err != nil {
		return fmt.Errorf("mfa code counts: %s: %w", what, err)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = fn(ctx, c.q.WithTx(tx), person)
	} else {
		err = c.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, c.q.WithTx(tx), person) })
	}
	if err != nil {
		return fmt.Errorf("mfa code counts: %s: %w", what, err)
	}
	return nil
}

// Get satisfies [mfa.CodeCounts].
func (c *MfaCodeCountsPG) Get(ctx context.Context, personID string) (mfa.CodeCount, error) {
	var out mfa.CodeCount
	err := c.run(ctx, "get", personID, func(ctx context.Context, q *db.Queries, person pgtype.UUID) error {
		row, err := q.GetMfaCodeCount(ctx, person)
		out = mfa.CodeCount{Failed: int(row.FailedCodes), LockedUntil: pgconv.TimeFromPg(row.CodeLockedUntil)}
		return err
	})
	return out, err
}

// Register satisfies [mfa.CodeCounts]. The attempt is refused with an error when the person has no row.
func (c *MfaCodeCountsPG) Register(ctx context.Context, personID string, p mfa.CodeLockPolicy, now time.Time) (mfa.CodeAttempt, error) {
	locks := make([]float64, len(p.Locks))
	for i, d := range p.Locks {
		locks[i] = d.Seconds()
	}
	var out mfa.CodeAttempt
	err := c.run(ctx, "register", personID, func(ctx context.Context, q *db.Queries, person pgtype.UUID) error {
		row, err := q.RegisterMfaCode(ctx, db.RegisterMfaCodeParams{
			PersonID: person, Now: pgconv.PgRequiredTimestamp(now), PerLock: int32(p.PerLock), LockSecs: locks, //nolint:gosec // a policy knob, small
		})
		out = mfa.CodeAttempt{Counted: row.Counted, Failed: int(row.FailedCodes), LockedUntil: pgconv.TimeFromPg(row.CodeLockedUntil)}
		return err
	})
	if err != nil {
		return mfa.CodeAttempt{}, err
	}
	return out, nil
}

// Clear satisfies [mfa.CodeCounts].
func (c *MfaCodeCountsPG) Clear(ctx context.Context, personID string, own, now time.Time) (mfa.CodeCount, bool, error) {
	var (
		was     mfa.CodeCount
		cleared bool
	)
	err := c.run(ctx, "clear", personID, func(ctx context.Context, q *db.Queries, person pgtype.UUID) error {
		row, err := q.ClearMfaCodes(ctx, db.ClearMfaCodesParams{PersonID: person, Now: pgconv.PgRequiredTimestamp(now), OwnLock: pgconv.PgTimestamp(own)})
		was, cleared = mfa.CodeCount{Failed: int(row.FailedCodes), LockedUntil: pgconv.TimeFromPg(row.LockedUntil)}, row.Cleared
		return err
	})
	return was, cleared, err
}

// Reset satisfies [mfa.CodeCounts].
func (c *MfaCodeCountsPG) Reset(ctx context.Context, personID string) error {
	return c.run(ctx, "reset", personID, func(ctx context.Context, q *db.Queries, person pgtype.UUID) error {
		return q.ResetMfaCodes(ctx, person)
	})
}
