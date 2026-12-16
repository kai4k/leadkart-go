package mfa

import "context"

// Repository keeps factors with their live recovery codes (one aggregate: a code is used or replaced
// only through its factor, under the factor's row lock, so a code is used once and a TOTP step is
// accepted once even across replicas).
type Repository interface {
	// Add stores a new factor and its codes; [ErrLiveFactorExists] if the person holds a live one.
	Add(ctx context.Context, f *Factor) error
	// UpdateByID loads the factor (any state) under a row lock, runs fn, and stores what fn changed
	// when it answers true. [ErrFactorNotFound] if there is no such factor.
	UpdateByID(ctx context.Context, id string, fn func(f *Factor) (bool, error)) error
	// GetLive is the person's live (unrevoked) factor, confirmed or not; [ErrFactorNotFound] if none.
	GetLive(ctx context.Context, personID string) (*Factor, error)
	// GetForChallenge is the person's live factor that the sign-in challenge challengeID enrolled;
	// [ErrFactorNotFound] if none.
	GetForChallenge(ctx context.Context, personID, challengeID string) (*Factor, error)
}
