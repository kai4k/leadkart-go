package hosttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// claimsVerifier verifies any bearer token as c.
type ClaimsVerifier struct{ C *jwt.Claims }

func (v ClaimsVerifier) Verify(string) (*jwt.Claims, error) { return v.C, nil }

// freshStamps vouches for every caller's stamp and session.
type FreshStamps struct{}

func (FreshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}
