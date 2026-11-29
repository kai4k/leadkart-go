//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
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

// Owner rule 2026-11-29 (no per-address limit on sign-in; the password-work gate is per
// person): forty reps behind one office or carrier address, each their own account,
// signing in at the same instant at 9:30, all get their answer. Production limits and
// the production Argon2 gate (16 slots, 4 reserved, 2 s queue, 1 check per person): the
// forty share the pool and finish within the queue; none is 429 or 503.
func TestE2E_Login_FortyAtOnceFromOneAddress(t *testing.T) {
	f, _ := newE2EChainFixture(t, func(c *config.AppConfig) {
		c.RateLimit = config.Defaults().RateLimit
		c.Argon2 = config.Defaults().Argon2
	})
	owner := f.registerAndLogin(t, "office")
	const reps = 40
	type cred struct{ email, password string }
	creds := make([]cred, reps)
	for i := range reps {
		m := f.createMember(t, owner, fmt.Sprintf("rep%02d", i))
		creds[i] = cred{m.email, m.password}
	}
	office := map[string]string{"X-Forwarded-For": "198.51.100.93"}
	statuses := make([]int, reps)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, c := range creds {
		wg.Go(func() {
			<-start
			r, err := f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
				ports.LoginRequest{Email: c.email, Password: c.password, DeviceLabel: "office"}, office)
			if err != nil {
				statuses[i] = -1
				return
			}
			statuses[i] = r.status
		})
	}
	close(start)
	wg.Wait()
	for i, s := range statuses {
		if s != http.StatusOK && s != http.StatusUnauthorized {
			t.Errorf("rep %d of %d behind one address = %d, want 200 (or 401), never 429 or 503 (all: %v)", i+1, reps, s, statuses)
		}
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
