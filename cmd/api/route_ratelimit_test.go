package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

type noVerifier struct{}

func (noVerifier) Verify(string) (*jwt.Claims, error) { return nil, http.ErrNoCookie }

type noStamp struct{}

func (noStamp) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return false, false, nil
}

// Every per-route limit must sit on a pattern the identity module really
// registers: a path rename would otherwise drop its limit without any failure.
func TestRouteRateLimits_KeysAreRegisteredRoutes(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, silentLogger(), app.Application{}, noVerifier{}, noStamp{})
	documentsports.AddRoutes(mux, silentLogger(), documentsapp.Application{}, noVerifier{}, noStamp{})
	registered := func(key string) {
		t.Helper()
		method, path, _ := strings.Cut(key, " ")
		path = strings.NewReplacer("{", "", "}", "").Replace(path)
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		if _, pattern := mux.Handler(req); pattern != key {
			t.Errorf("limit key %q resolves to registered pattern %q", key, pattern)
		}
	}
	limits := routeRateLimits(config.Defaults().RateLimit)
	if len(limits) != 2 {
		t.Fatalf("%d per-address route limits, want 2 (tenant registration, shared documents)", len(limits))
	}
	for key, cfg := range limits {
		if cfg.RatePerSecond <= 0 || cfg.Burst <= 0 {
			t.Errorf("%s: non-positive limit %+v", key, cfg)
		}
		registered(key)
	}
	// The credential routes are limited per person and never per address (owner
	// decision 2026-11-29): sign-in in the chain by the account its body names,
	// refresh by its handler.
	accounts := accountRateLimits(config.Defaults().RateLimit)
	if len(accounts) != 1 {
		t.Fatalf("%d account limits, want 1 (login)", len(accounts))
	}
	personLimited := append([]string{}, tokenLimitedRoutes...)
	for key := range accounts {
		personLimited = append(personLimited, key)
	}
	for _, key := range personLimited {
		registered(key)
		if _, ok := limits[key]; ok {
			t.Errorf("credential route %s has a per-address limit", key)
		}
	}
	// login, refresh and the two company-choice routes (ADR 0079)
	if len(personLimited) != 4 {
		t.Fatalf("%d person-limited routes, want 4", len(personLimited))
	}
	// Review T7 M2: the company switch is signed in, so the global limiter keys it by member (no
	// NAT reason to exempt it) and still counts a flood of bad tokens by address; its handler
	// spends the person's company_choice budget on top.
	if slices.Contains(personLimited, "POST /api/v1/auth/company-switches") {
		t.Error("the company switch is exempt from the per-address limiters, want it under the global limiter")
	}
}

// The config package cannot import the identity domain, so its floor for the sign-in
// burst is pinned here to the lockout it must reach.
func TestMinLoginBurst_IsTheLockoutThresholdPlusTwo(t *testing.T) {
	t.Parallel()
	if config.MinLoginBurst != person.MaxFailedLogins+2 {
		t.Fatalf("config.MinLoginBurst = %d, want person.MaxFailedLogins + 2 = %d", config.MinLoginBurst, person.MaxFailedLogins+2)
	}
}

// The refill floor of the sign-in bucket is the time the lockout holds an account (the
// lock's length, not its counting window): pinned here for the same reason.
func TestLoginLockoutDuration_IsTheLockoutsLength(t *testing.T) {
	t.Parallel()
	if config.LoginLockoutDuration != person.LockoutDuration {
		t.Fatalf("config.LoginLockoutDuration = %v, want person.LockoutDuration = %v", config.LoginLockoutDuration, person.LockoutDuration)
	}
}

// Every route that keeps a secret out of the idempotency store must be registered: a path rename
// would otherwise store the secret again.
func TestReplayFields_KeysAreRegisteredRoutes(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, silentLogger(), app.Application{}, noVerifier{}, noStamp{})
	documentsports.AddRoutes(mux, silentLogger(), documentsapp.Application{}, noVerifier{}, noStamp{})
	for key := range replayFields() {
		method, path, _ := strings.Cut(key, " ")
		path = strings.NewReplacer("{", "", "}", "").Replace(path)
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		if _, pattern := mux.Handler(req); pattern != key {
			t.Errorf("replay key %q resolves to registered pattern %q", key, pattern)
		}
	}
}
