//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Owner decision 2026-11-29 (the live suite's "too many wrong passwords lock the
// member" met a 429 before the 423): under the PRODUCTION limits, through the real
// chain and the real identity module, one person's wrong passwords from one office
// address reach the lockout, never the limiter, and an unknown address gets the same
// answers; a colleague behind the same address still signs in.
func TestE2E_Login_ProductionLimitsLetWrongPasswordsReachTheLockout(t *testing.T) {
	f, _ := newE2EChainFixture(t, func(c *config.AppConfig) { c.RateLimit = config.Defaults().RateLimit })
	victim := f.registerAndLogin(t, "lockme")
	colleague := f.registerAndLogin(t, "colleague")
	const office = "198.51.100.90"
	try := func(addr, password string) int {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "limit"},
			map[string]string{"X-Forwarded-For": office}).status
	}
	run := func(addr string) []int {
		var statuses []int
		for range person.MaxFailedLogins + 1 {
			statuses = append(statuses, try(addr, "Wrong-Password-1!"))
		}
		return statuses
	}
	known := run(victim.Email)
	for i, s := range known {
		want := http.StatusUnauthorized
		if i >= person.MaxFailedLogins-1 {
			want = http.StatusLocked
		}
		if s != want {
			t.Fatalf("wrong password %d = %d, want %d (all: %v)", i+1, s, want, known)
		}
	}
	if unknown := run(fmt.Sprintf("nobody-%s@e2e.test", ids.NewV7().String())); !slices.Equal(known, unknown) {
		t.Fatalf("an unknown address answered %v, a known one %v", unknown, known)
	}
	if s := try(colleague.Email, colleague.Password); s != http.StatusOK {
		t.Fatalf("a colleague behind the same address = %d, want 200", s)
	}
}

// Refresh meets no per-address limit (owner decision 2026-11-29): its budget is the
// session's. One session over its budget answers 429 with Retry-After, while a
// colleague's session behind the same office address refreshes.
func TestE2E_Refresh_TheBudgetIsTheSessionsNotTheAddresss(t *testing.T) {
	f, _ := newE2EChainFixture(t, func(c *config.AppConfig) {
		c.RateLimit.Refresh = config.RouteLimit{PerMinute: 0.01, Burst: 2}
	})
	rep := f.registerAndLogin(t, "budget")
	colleague := f.registerAndLogin(t, "budget-colleague")
	office := map[string]string{"X-Forwarded-For": "198.51.100.91"}
	refresh := func(token string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/refresh", "", ports.RefreshRequest{RefreshToken: token}, office)
	}
	token := rep.RefreshToken
	for i := range 2 {
		r := refresh(token)
		if r.status != http.StatusOK {
			t.Fatalf("refresh %d = %d %s, want 200", i+1, r.status, r.body)
		}
		var out ports.LoginResponse
		if err := json.Unmarshal(r.body, &out); err != nil {
			t.Fatal(err)
		}
		token = out.RefreshToken
	}
	over := refresh(token)
	if over.status != http.StatusTooManyRequests || over.header.Get("Retry-After") == "" {
		t.Fatalf("the session's third refresh = %d (Retry-After %q), want 429 with Retry-After", over.status, over.header.Get("Retry-After"))
	}
	if r := refresh(colleague.RefreshToken); r.status != http.StatusOK {
		t.Fatalf("a colleague's refresh behind the same address = %d, want 200", r.status)
	}
}
