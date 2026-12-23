package hosttest

import (
	"context"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

type NoVerifier struct{}

func (NoVerifier) Verify(string) (*jwt.Claims, error) { return nil, http.ErrNoCookie }

type NoStamp struct{}

func (NoStamp) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return false, false, nil
}
