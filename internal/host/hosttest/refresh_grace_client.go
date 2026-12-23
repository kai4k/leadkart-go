//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// refreshFrom presents tok to POST /auth/refresh as the client xff.
func (f HTTPFixture) RefreshFrom(ctx context.Context, xff, tok string) (int, ports.LoginResponse, error) {
	resp, err := f.TryDo(ctx, http.MethodPost, "/api/v1/auth/refresh", "", ports.RefreshRequest{RefreshToken: tok},
		map[string]string{"X-Forwarded-For": xff})
	if err != nil {
		return 0, ports.LoginResponse{}, err
	}
	var lr ports.LoginResponse
	if resp.Status == http.StatusOK {
		_ = json.Unmarshal(resp.Body, &lr) // arch-test:ignore-err - a body that does not decode leaves the empty token the caller asserts on
	}
	return resp.Status, lr, nil
}

func (f HTTPFixture) MustRefreshFrom(t *testing.T, xff, tok string) (int, ports.LoginResponse) {
	t.Helper()
	st, lr, err := f.RefreshFrom(t.Context(), xff, tok)
	if err != nil {
		t.Fatalf("refresh from %s: %v", xff, err)
	}
	return st, lr
}

func (f HTTPFixture) RevokeReasonOf(t *testing.T, tok string) string {
	t.Helper()
	return identitytest.TokenFamilyRevokeReason(t.Context(), t, f.Pool, refreshmint.HashOf(tok))
}
