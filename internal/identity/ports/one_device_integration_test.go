//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture's Postgres start bounds itself; every request carries t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Owner decision 2026-11-29: "1 person can login from 1 device at a time only. If he
// tries to sign in from other device sign out from other one." Through the real stack
// (Postgres, the Redis-backed session guard, the outbox): the earlier device's access
// token answers 401 session_replaced on its very next request (not when it expires),
// its refresh answers 401 refresh_rejected with reason session_replaced, and the new
// device works.
func TestHTTP_OneDevice_ASignInEndsTheOtherDevice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	laptop := f.RegisterAndLogin(t, "onedevice")
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, laptop.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("the laptop before the second sign-in: %d %s", r.Status, r.Body) // warms the cached guard
	}

	phone := f.LoginPair(t, laptop.Email, laptop.Password)

	r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, laptop.AccessToken, nil)
	if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
		t.Fatalf("the laptop's access token after the phone signed in: %d %s; want 401 session_replaced", r.Status, r.Body)
	}
	if !strings.Contains(r.Header.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("the 401 carries no Bearer challenge: %q", r.Header.Get("WWW-Authenticate"))
	}
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, phone.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("the phone's token: %d %s; want 200", r.Status, r.Body)
	}

	ref := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: laptop.RefreshToken})
	var rejected ports.ErrorResponse
	if err := json.Unmarshal(ref.Body, &rejected); err != nil {
		t.Fatal(err)
	}
	if ref.Status != http.StatusUnauthorized || rejected.Error != "refresh_rejected" || rejected.Reason != ports.RefreshReasonSessionReplaced {
		t.Fatalf("the laptop's refresh: %d %s; want 401 refresh_rejected reason session_replaced", ref.Status, ref.Body)
	}
	if ref := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: phone.RefreshToken}); ref.Status != http.StatusOK {
		t.Fatalf("the phone's refresh: %d %s; want 200", ref.Status, ref.Body)
	}
}

// Review PSR-M3: signing out ends the access token at once, not at its expiry. Sign-out,
// revoking this device and signing out everywhere leave the person with no session,
// so the signed-out token answers 401 session_replaced on its very next request (the
// cached guard was warm). "Sign out my other devices" keeps this one working.
func TestHTTP_OneDevice_SigningOutEndsTheAccessTokenAtOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "signout-now")
	refused := func(t *testing.T, step, token string) {
		t.Helper()
		if r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, token, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
			t.Fatalf("%s: the signed-out access token answers %d %s; want 401 session_replaced", step, r.Status, r.Body)
		}
	}
	warm := func(t *testing.T, token string) {
		t.Helper()
		if r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, token, nil); r.Status != http.StatusOK {
			t.Fatalf("before signing out: %d %s", r.Status, r.Body)
		}
	}

	warm(t, reg.AccessToken)
	if r := f.PostJSON(t, "/api/v1/auth/logout", ports.LogoutRequest{RefreshToken: reg.RefreshToken}); r.Status != http.StatusNoContent {
		t.Fatalf("logout: %d %s", r.Status, r.Body)
	}
	refused(t, "logout", reg.AccessToken)

	other := f.LoginPair(t, reg.Email, reg.Password)
	warm(t, other.AccessToken)
	if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions", other.AccessToken, ports.RevokeAllSessionsRequest{ExceptCurrent: true}); r.Status != http.StatusOK && r.Status != http.StatusNoContent {
		t.Fatalf("sign out other devices: %d %s", r.Status, r.Body)
	}
	warm(t, other.AccessToken) // the kept device still works
	if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions", other.AccessToken, ports.RevokeAllSessionsRequest{}); r.Status != http.StatusOK && r.Status != http.StatusNoContent {
		t.Fatalf("sign out everywhere: %d %s", r.Status, r.Body)
	}
	refused(t, "sign out everywhere", other.AccessToken)
}

// Two sign-ins of one person racing: both succeed (each verified the password), they
// serialise on the person row, and the one that commits last is the one session left.
// Exactly one of the returned access tokens works; every other answers session_replaced.
func TestHTTP_OneDevice_RacingSignInsLeaveExactlyOneSession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "onedevice-race")
	const racers = 4
	tokens := make([]string, racers)
	errs := make([]string, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			r, err := f.TryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
				ports.LoginRequest{Email: reg.Email, Password: reg.Password, DeviceLabel: "racer"}, nil)
			if err != nil || r.Status != http.StatusOK {
				errs[i] = string(r.Body)
				return
			}
			var lr ports.LoginResponse
			if err := json.Unmarshal(r.Body, &lr); err != nil {
				errs[i] = err.Error()
				return
			}
			tokens[i] = lr.AccessToken
		})
	}
	wg.Wait()
	working := 0
	for i, tok := range tokens {
		if tok == "" {
			t.Fatalf("sign-in %d failed: %s", i, errs[i])
		}
		r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, tok, nil)
		switch {
		case r.Status == http.StatusOK:
			working++
		case r.Status == http.StatusUnauthorized && hosttest.ErrCodeOf(r) == "session_replaced":
		default:
			t.Fatalf("token %d: %d %s; want 200 or 401 session_replaced", i, r.Status, r.Body)
		}
	}
	if working != 1 {
		t.Fatalf("%d of %d racing sign-ins left a working session, want exactly 1", working, racers)
	}
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CapabilitiesPath, reg.AccessToken, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
		t.Fatalf("the first device after the race: %d %s; want 401 session_replaced", r.Status, r.Body)
	}
}
