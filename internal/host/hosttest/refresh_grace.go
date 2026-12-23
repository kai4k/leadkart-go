//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// graceClock is a frozen instant the test advances by hand: the grace window is
// decided on it, so no test sleeps.
type graceClock struct{ ns atomic.Int64 }

func NewGraceClock() *graceClock {
	c := &graceClock{}
	c.ns.Store(time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *graceClock) Now() time.Time { return time.Unix(0, c.ns.Load()).UTC() }

func (c *graceClock) Advance(d time.Duration) { c.ns.Add(int64(d)) }

const HTTPGrace = 30 * time.Second

// refreshWith presents tok to POST /auth/refresh and returns the status and the
// decoded body of a 200. It never fails the test, so goroutines can use it.
func (f HTTPFixture) RefreshWith(ctx context.Context, tok string) (int, ports.LoginResponse, error) {
	resp, err := f.TryDo(ctx, http.MethodPost, "/api/v1/auth/refresh", "", ports.RefreshRequest{RefreshToken: tok}, nil)
	if err != nil {
		return 0, ports.LoginResponse{}, err
	}
	var lr ports.LoginResponse
	if resp.Status == http.StatusOK {
		_ = json.Unmarshal(resp.Body, &lr) // arch-test:ignore-err - a body that does not decode leaves the empty token the caller asserts on
	}
	return resp.Status, lr, nil
}

func (f HTTPFixture) MustRefresh(t *testing.T, tok string) (int, ports.LoginResponse) {
	t.Helper()
	st, lr, err := f.RefreshWith(t.Context(), tok)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	return st, lr
}

// countFamilyTokens counts the rows of the family that holds refreshToken.
func CountFamilyTokens(t *testing.T, pool *pgxpool.Pool, refreshToken string) int {
	t.Helper()
	return identitytest.CountFamilyTokens(t, pool, refreshmint.HashOf(refreshToken))
}
