package hosttest

import (
	"context"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// NoVerifier is a verifier that rejects every token.
type NoVerifier struct{}

// Verify returns the claims for the token.
func (NoVerifier) Verify(string) (*jwt.Claims, error) { return nil, http.ErrNoCookie }

// NoStamp is a stamp checker that reports nothing fresh.
type NoStamp struct{}

// IsFresh reports freshness.
func (NoStamp) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return false, false, nil
}
