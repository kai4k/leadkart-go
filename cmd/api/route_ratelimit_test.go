package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

type noVerifier struct{}

func (noVerifier) Verify(string) (*jwt.Claims, error) { return nil, http.ErrNoCookie }

type noStamp struct{}

func (noStamp) IsFresh(context.Context, string, string) (bool, error) { return false, nil }

// Every per-route limit must sit on a pattern the identity module really
// registers: a path rename would otherwise drop its limit without any failure.
func TestRouteRateLimits_KeysAreRegisteredRoutes(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, silentLogger(), app.Application{}, noVerifier{}, noStamp{})
	limits := routeRateLimits(config.Defaults().RateLimit)
	if len(limits) != 6 {
		t.Fatalf("%d route limits, want 6", len(limits))
	}
	for key, cfg := range limits {
		if cfg.RatePerSecond <= 0 || cfg.Burst <= 0 {
			t.Errorf("%s: non-positive limit %+v", key, cfg)
		}
		method, path, _ := strings.Cut(key, " ")
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		if _, pattern := mux.Handler(req); pattern != key {
			t.Errorf("limit key %q resolves to registered pattern %q", key, pattern)
		}
	}
	accounts := accountRateLimits(config.Defaults().RateLimit)
	if len(accounts) != 2 {
		t.Fatalf("%d account limits, want 2 (login, request-password-reset)", len(accounts))
	}
	for key, pair := range accounts {
		ceiling, ok := limits[key]
		if !ok {
			t.Errorf("account route %s has no per-client ceiling", key)
			continue
		}
		if ceiling.RatePerSecond < pair.RatePerSecond || ceiling.Burst < pair.Burst {
			t.Errorf("%s: ceiling %+v below its pair limit %+v", key, ceiling, pair)
		}
	}
}

// The config package cannot import the identity domain, so its floor for the sign-in
// pair burst is pinned here to the lockout it must reach.
func TestMinLoginPairBurst_IsTheLockoutThresholdPlusTwo(t *testing.T) {
	t.Parallel()
	if config.MinLoginPairBurst != person.MaxFailedLogins+2 {
		t.Fatalf("config.MinLoginPairBurst = %d, want person.MaxFailedLogins + 2 = %d", config.MinLoginPairBurst, person.MaxFailedLogins+2)
	}
}

// The refill floor of the sign-in buckets is the time the lockout holds an account (the
// lock's length, not its counting window): pinned here for the same reason.
func TestLoginLockoutDuration_IsTheLockoutsLength(t *testing.T) {
	t.Parallel()
	if config.LoginLockoutDuration != person.LockoutDuration {
		t.Fatalf("config.LoginLockoutDuration = %v, want person.LockoutDuration = %v", config.LoginLockoutDuration, person.LockoutDuration)
	}
}
