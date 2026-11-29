//go:build integration

// arch-test:no-timeout-needed — newE2EFixture's Postgres start bounds itself; every request carries t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const capabilitiesPath = "/api/v1/auth/me/capabilities"

// Owner decision 2026-11-29: "1 person can login from 1 device at a time only. If he
// tries to sign in from other device sign out from other one." Through the real stack
// (Postgres, the Redis-backed session guard, the outbox): the earlier device's access
// token answers 401 session_replaced on its very next request (not when it expires),
// its refresh answers 401 refresh_rejected with reason session_replaced, and the new
// device works.
func TestE2E_OneDevice_ASignInEndsTheOtherDevice(t *testing.T) {
	f := newE2EFixture(t)
	laptop := f.registerAndLogin(t, "onedevice")
	if r := f.authedJSON(t, http.MethodGet, capabilitiesPath, laptop.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("the laptop before the second sign-in: %d %s", r.status, r.body) // warms the cached guard
	}

	phone := f.loginPair(t, laptop.Email, laptop.Password)

	r := f.authedJSON(t, http.MethodGet, capabilitiesPath, laptop.AccessToken, nil)
	if r.status != http.StatusUnauthorized || errCodeOf(r) != "session_replaced" {
		t.Fatalf("the laptop's access token after the phone signed in: %d %s; want 401 session_replaced", r.status, r.body)
	}
	if !strings.Contains(r.header.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("the 401 carries no Bearer challenge: %q", r.header.Get("WWW-Authenticate"))
	}
	if r := f.authedJSON(t, http.MethodGet, capabilitiesPath, phone.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("the phone's token: %d %s; want 200", r.status, r.body)
	}

	ref := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: laptop.RefreshToken})
	var rejected ports.ErrorResponse
	if err := json.Unmarshal(ref.body, &rejected); err != nil {
		t.Fatal(err)
	}
	if ref.status != http.StatusUnauthorized || rejected.Error != "refresh_rejected" || rejected.Reason != ports.RefreshReasonSessionReplaced {
		t.Fatalf("the laptop's refresh: %d %s; want 401 refresh_rejected reason session_replaced", ref.status, ref.body)
	}
	if ref := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: phone.RefreshToken}); ref.status != http.StatusOK {
		t.Fatalf("the phone's refresh: %d %s; want 200", ref.status, ref.body)
	}
}

// Two sign-ins of one person racing: both succeed (each verified the password), they
// serialise on the person row, and the one that commits last is the one session left.
// Exactly one of the returned access tokens works; every other answers session_replaced.
func TestE2E_OneDevice_RacingSignInsLeaveExactlyOneSession(t *testing.T) {
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "onedevice-race")
	const racers = 4
	tokens := make([]string, racers)
	errs := make([]string, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			r, err := f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
				ports.LoginRequest{Email: reg.Email, Password: reg.Password, DeviceLabel: "racer"}, nil)
			if err != nil || r.status != http.StatusOK {
				errs[i] = string(r.body)
				return
			}
			var lr ports.LoginResponse
			if err := json.Unmarshal(r.body, &lr); err != nil {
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
		r := f.authedJSON(t, http.MethodGet, capabilitiesPath, tok, nil)
		switch {
		case r.status == http.StatusOK:
			working++
		case r.status == http.StatusUnauthorized && errCodeOf(r) == "session_replaced":
		default:
			t.Fatalf("token %d: %d %s; want 200 or 401 session_replaced", i, r.status, r.body)
		}
	}
	if working != 1 {
		t.Fatalf("%d of %d racing sign-ins left a working session, want exactly 1", working, racers)
	}
	if r := f.authedJSON(t, http.MethodGet, capabilitiesPath, reg.AccessToken, nil); r.status != http.StatusUnauthorized || errCodeOf(r) != "session_replaced" {
		t.Fatalf("the first device after the race: %d %s; want 401 session_replaced", r.status, r.body)
	}
}
