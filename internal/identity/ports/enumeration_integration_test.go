//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Real Postgres counter against the phantom counter, through the real HTTP stack:
// ten wrong passwords lock a real account and an unknown address on the same
// attempt, with the same status, error code and Retry-After.
func TestHTTP_Login_LockoutSurfaceIdenticalForRealAndUnknownEmail(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	real := f.RegisterAndLogin(t, "enum")
	realSeq := f.FailedLogins(t, real.Email, 11)
	unknownSeq := f.FailedLogins(t, fmt.Sprintf("nobody-here-%s@http.test", ids.NewV7().String()), 11)
	if !slices.Equal(realSeq, unknownSeq) {
		t.Fatalf("observable surface differs:\n real:    %+v\n unknown: %+v", realSeq, unknownSeq)
	}
	if realSeq[8].Status != http.StatusUnauthorized || realSeq[9].Status != http.StatusLocked {
		t.Fatalf("attempts 9 and 10: %d, %d; want 401 then 423", realSeq[8].Status, realSeq[9].Status)
	}
	if realSeq[9].RetryAfter == "" {
		t.Fatal("423 without Retry-After")
	}
}

// A locked real account stays locked for the CORRECT password too, with the same
// answer an unknown address gets for any password.
func TestHTTP_Login_LockedAccountAnswersTheSameForTheCorrectPassword(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	real := f.RegisterAndLogin(t, "enumlock")
	f.FailedLogins(t, real.Email, 10)
	resp := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: real.Email, Password: real.Password, DeviceLabel: "enum"})
	if resp.Status != http.StatusLocked || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("locked account with the correct password: %d (Retry-After %q), want 423", resp.Status, resp.Header.Get("Retry-After"))
	}
}
