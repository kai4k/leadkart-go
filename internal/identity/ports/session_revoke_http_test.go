package ports

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
)

type inlineUoW struct{}

func (inlineUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

// A session that is not the caller's answers exactly as one that does not exist.
func TestHandleRevokeSession_UnknownSessionIs404(t *testing.T) {
	t.Parallel()
	a := app.Application{}
	a.Commands.RevokeSession = command.NewRevokeSessionHandler(
		refreshtokentest.NewFakeRepository(), persontest.NewFakeRepository(), inlineUoW{}, time.Now)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/", nil)
	r = r.WithContext(authn.WithClaims(r.Context(), &jwt.Claims{RegisteredClaims: jwtv5.RegisteredClaims{Subject: ids.NewV7().String()}}))
	r.SetPathValue("familyId", ids.NewV7().String())
	rec := httptest.NewRecorder()
	handleRevokeSession(slog.New(slog.DiscardHandler), a).ServeHTTP(rec, r)

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"session_not_found"`) {
		t.Fatalf("status %d body %s, want 404 session_not_found", rec.Code, rec.Body.String())
	}
}

func TestWriteActivationError_ABadRequestShapeIs400(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	writeActivationError(rec, slog.New(slog.DiscardHandler), r, command.ErrActivationRequestInvalid)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_body"`) {
		t.Fatalf("status %d body %s, want 400 invalid_body", rec.Code, rec.Body.String())
	}
}
