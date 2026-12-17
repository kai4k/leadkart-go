package mfa

import "context"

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
