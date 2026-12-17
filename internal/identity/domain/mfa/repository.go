package mfa

import (
	"context"
	"time"
)

// Repository keeps factors with their live recovery codes (one aggregate: a code is used or replaced
// only through its factor, under the factor's row lock, so a code is used once and a TOTP step is
// accepted once even across replicas). A person holds at most one live factor (confirmed, unrevoked)
// and at most one pending factor (unconfirmed, unrevoked). No read opens the secret.
type Repository interface {
	// Add stores a new factor and its codes; [ErrLiveFactorExists] or [ErrPendingFactorExists] if the
	// person already holds one in that state.
	Add(ctx context.Context, f *Factor) error
	// UpdateByID loads the factor (any state) under a row lock, runs fn, and stores what fn changed
	// when it answers true ([ErrLiveFactorExists] when a confirmation meets another live factor).
	// [ErrFactorNotFound] if there is no such factor.
	UpdateByID(ctx context.Context, id string, fn func(f *Factor) (bool, error)) error
	// GetLive is the person's live factor (confirmed, unrevoked); [ErrFactorNotFound] if none. A
	// pending factor is never live.
	GetLive(ctx context.Context, personID string) (*Factor, error)
	// GetPending is the person's pending factor (unconfirmed, unrevoked); [ErrFactorNotFound] if none.
	GetPending(ctx context.Context, personID string) (*Factor, error)
	// GetForChallenge is the person's pending factor that the sign-in challenge challengeID enrolled;
	// [ErrFactorNotFound] if none.
	GetForChallenge(ctx context.Context, personID, challengeID string) (*Factor, error)
}

// CodeCounts keeps each person's count of wrong second-factor codes and the lock on them ([CodeCount]), one
// count a person shared by every replica. Register commits whatever happens to the rest of the attempt unless
// its caller opened a transaction; every method joins one that is open. A person who never spent an attempt of
// the MFA budget has no row: Register refuses them with an error (no code is checked uncounted).
type CodeCounts interface {
	// Get is the person's count (zero when they have none).
	Get(ctx context.Context, personID string) (CodeCount, error)
	// Register is [CodeCount.Register] on the stored count in one atomic statement, so of N codes at once no more
	// are counted, and so checked, than the next lock leaves.
	Register(ctx context.Context, personID string, p CodeLockPolicy, now time.Time) (CodeAttempt, error)
	// Clear takes the count and the lock back to zero after a right code, if [CodeCount.ClearableBy] (own,
	// now); else it changes nothing. It answers the count as it stood, under its row lock.
	Clear(ctx context.Context, personID string, own, now time.Time) (was CodeCount, cleared bool, err error)
	// Reset takes them back to zero whatever stands: the factor was reset.
	Reset(ctx context.Context, personID string) error
}
