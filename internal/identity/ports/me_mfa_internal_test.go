package ports

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

type failingFactorReader struct{}

func (failingFactorReader) GetLive(context.Context, string) (*mfa.Factor, error) {
	return nil, errors.New("connection reset")
}

// Review sec2 M-2: a factor read that fails must not answer the pair (not required, not enrolled) on
// which the BFF skips its step-up; a staff session reads as required.
func TestMyMfa_FailsClosedOnAReadError(t *testing.T) {
	t.Parallel()
	a := app.Application{Queries: app.Queries{MfaStatus: query.NewMfaStatusHandler(failingFactorReader{}, false)}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	staff := myMfa(t.Context(), log, a, &jwt.Claims{IsPlatform: true})
	if !staff.Required {
		t.Fatalf("a staff session's mfa on a read error = %+v, want required", staff)
	}
	if other := myMfa(t.Context(), log, a, &jwt.Claims{}); other.Required || other.Enrolled {
		t.Fatalf("a company session's mfa on a read error = %+v, want neither (never offered)", other)
	}
}
