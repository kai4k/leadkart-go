//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — the lifetime is measured on the injected clock (a
// frozen, manually advanced instant); the requests cross HTTP and Postgres.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Fix round 13, item 12: a session ends at Refresh.AbsoluteTTL (14 days here)
// after its login even though it was refreshed every day; the refusal names the
// reason the BFF maps to "sign in again", and the family is revoked.
func TestHTTP_Refresh_AbsoluteLifetimeEndsAnOtherwiseHealthySession(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureGrace(t, clock.Now, false, 0)
	tn := f.RegisterAndLogin(t, "absolute")
	const abs = 14 * 24 * time.Hour
	start := clock.Now()

	tok := tn.RefreshToken
	for day := 1; day <= 13; day++ {
		clock.Advance(24 * time.Hour)
		st, lr := f.MustRefresh(t, tok)
		if st != http.StatusOK {
			t.Fatalf("day %d: %d", day, st)
		}
		tok = lr.RefreshToken
	}
	clock.Advance(24*time.Hour - time.Second) // one second before the deadline
	if got := clock.Now().Sub(start); got != abs-time.Second {
		t.Fatalf("test clock at %v, want %v", got, abs-time.Second)
	}
	st, lr := f.MustRefresh(t, tok)
	if st != http.StatusOK {
		t.Fatalf("one second before the absolute lifetime: %d, want 200", st)
	}
	tok = lr.RefreshToken

	clock.Advance(2 * time.Second) // one second after
	r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: tok})
	e := hosttest.DecodeError(t, r.Body)
	if r.Status != http.StatusUnauthorized || e.Error != ports.ErrCodeRefreshRejected || e.Reason != ports.RefreshReasonSessionExpired {
		t.Fatalf("after the absolute lifetime: %d %s, want 401 refresh_rejected / session_expired", r.Status, r.Body)
	}
	reason := identitytest.TokenFamilyRevokeReason(t.Context(), t, f.Pool, refreshmint.HashOf(tok))
	if reason != "absolute_ttl" {
		t.Fatalf("revoke reason %q, want absolute_ttl", reason)
	}
	// An unknown token has no reason: the arm names itself only to the session's holder.
	r2 := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: "not-a-token"})
	if e2 := hosttest.DecodeError(t, r2.Body); r2.Status != http.StatusUnauthorized || e2.Reason != "" {
		t.Fatalf("unknown token: %d %+v, want 401 without a reason", r2.Status, e2)
	}
}
