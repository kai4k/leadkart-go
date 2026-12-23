package hosttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// ClaimsVerifier verifies any bearer token as c.
type ClaimsVerifier struct{ C *jwt.Claims }

// Verify returns the claims for the token.
func (v ClaimsVerifier) Verify(string) (*jwt.Claims, error) { return v.C, nil }

// FreshStamps vouches for every caller's stamp and session.
type FreshStamps struct{}

// IsFresh reports freshness.
func (FreshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}
