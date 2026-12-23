//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context() or a 60 s
// context; the racing goroutines are joined by a WaitGroup.
//
// arch-test:no-synctest — the grace window is measured on the injected clock
// (a frozen, manually advanced instant), and the races cross the HTTP transport
// and Postgres, which a virtual clock cannot model.

// Fix round 13, item 3 through the real HTTP stack: a grace replay is accepted only
// from the client that rotated the token (the verified client address the limiters
// use, here the X-Forwarded-For of a trusted proxy), at most three times; anything
// else is reuse and revokes the family, leaving the audit event the SIEM
// subscriber reads. Only an HMAC of the client is stored.
package ports_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Refresh_GraceReplayIsBoundToTheClientThatRotated(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureGrace(t, clock.Now, false, hosttest.HTTPGrace)
	tn := f.RegisterAndLogin(t, "grace-bind")
	const victim, thief = "198.51.100.10", "203.0.113.99"

	if s, _ := f.MustRefreshFrom(t, victim, tn.RefreshToken); s != http.StatusOK { // the first presentation rotates
		t.Fatalf("rotate: %d", s)
	}
	// The victim's own client replays: same successor.
	s2, b := f.MustRefreshFrom(t, victim, tn.RefreshToken)
	if s2 != http.StatusOK {
		t.Fatalf("replay by the client that rotated: %d, want 200", s2)
	}
	revokedBefore := len(hosttest.OutboxActFor(t, f, "refresh_token_family_revoked"))

	// The thief holds the same just-rotated token, inside the window.
	clock.Advance(5 * time.Second)
	if s3, lr := f.MustRefreshFrom(t, thief, tn.RefreshToken); s3 != http.StatusUnauthorized || lr.RefreshToken != "" {
		t.Fatalf("replay by another client inside the window: %d %+v, want 401 and no token", s3, lr)
	}
	// The family is revoked: the victim's successor is dead too, the reason is the SIEM's trigger.
	if s4, _ := f.MustRefreshFrom(t, victim, b.RefreshToken); s4 != http.StatusUnauthorized {
		t.Fatalf("the victim's successor after the theft: %d, want 401", s4)
	}
	if got := f.RevokeReasonOf(t, tn.RefreshToken); got != "reuse_detected" {
		t.Fatalf("revoke reason %q, want reuse_detected", got)
	}
	if after := len(hosttest.OutboxActFor(t, f, "refresh_token_family_revoked")); after != revokedBefore+1 {
		t.Fatalf("family-revoked outbox rows %d -> %d, want exactly one more (the audit event of the refused replay)", revokedBefore, after)
	}
}

func TestHTTP_Refresh_ReplayBudgetOverrunRevokes(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureGrace(t, clock.Now, false, hosttest.HTTPGrace)
	tn := f.RegisterAndLogin(t, "grace-budget")
	const client = "198.51.100.20"

	_, first := f.MustRefreshFrom(t, client, tn.RefreshToken)
	for i := 1; i <= refreshtoken.MaxGraceReplays; i++ {
		clock.Advance(time.Second)
		s, lr := f.MustRefreshFrom(t, client, tn.RefreshToken)
		if s != http.StatusOK || lr.RefreshToken != first.RefreshToken {
			t.Fatalf("replay %d: %d same=%v", i, s, lr.RefreshToken == first.RefreshToken)
		}
	}
	clock.Advance(time.Second)
	if s, _ := f.MustRefreshFrom(t, client, tn.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("replay %d: %d, want 401", refreshtoken.MaxGraceReplays+1, s)
	}
	if s, _ := f.MustRefreshFrom(t, client, first.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("the family must be revoked after the overrun: %d", s)
	}
}

// Only an HMAC of the client is stored, and a token whose binding is NULL (every
// token that predates the migration) is strict.
func TestHTTP_Refresh_StoresAnHMACAndNullBindingIsStrict(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureGrace(t, clock.Now, false, hosttest.HTTPGrace)
	tn := f.RegisterAndLogin(t, "grace-hmac")
	const client = "198.51.100.30"

	_, a := f.MustRefreshFrom(t, client, tn.RefreshToken)
	var binding *string
	var replays int
	read := func() {
		t.Helper()
		row, err := db.New(f.Pool).GetRefreshTokenByHash(t.Context(), refreshmint.HashOf(tn.RefreshToken))
		if err != nil {
			t.Fatal(err)
		}
		binding, replays = row.ConsumedClientBinding, int(row.GraceReplays)
	}
	read()
	if binding == nil || len(*binding) != 64 || *binding == client || replays != 0 {
		t.Fatalf("stored binding %v replays %d, want a 64-hex HMAC that is not the address and 0 replays", binding, replays)
	}
	if s, _ := f.MustRefreshFrom(t, client, tn.RefreshToken); s != http.StatusOK {
		t.Fatalf("replay: %d", s)
	}
	read()
	if replays != 1 {
		t.Fatalf("replay counter %d, want 1", replays)
	}

	// A token consumed before the migration: NULL binding. Even its own client is refused.
	identitytest.ClearConsumedBinding(t.Context(), t, f.Pool, refreshmint.HashOf(tn.RefreshToken))
	if s, _ := f.MustRefreshFrom(t, client, tn.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("replay of a NULL-bound token: %d, want 401 (strict)", s)
	}
	if s, _ := f.MustRefreshFrom(t, client, a.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("the family must be revoked: %d", s)
	}
}

// 1 + MaxGraceReplays simultaneous presentations from one client: all answered 200
// with the same successor, ONE rotation row, and the replay counter is exact.
func TestHTTP_Refresh_ConcurrentSameClientCountsReplaysExactly(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureGrace(t, clock.Now, false, hosttest.HTTPGrace)
	tn := f.RegisterAndLogin(t, "grace-exact")
	const client = "198.51.100.40"
	const n = 1 + refreshtoken.MaxGraceReplays

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	start := make(chan struct{})
	statuses := make([]int, n)
	tokens := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			var lr ports.LoginResponse
			statuses[i], lr, errs[i] = f.RefreshFrom(ctx, client, tn.RefreshToken)
			tokens[i] = lr.RefreshToken
		})
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] != nil || statuses[i] != http.StatusOK || tokens[i] == "" || tokens[i] != tokens[0] {
			t.Fatalf("presentation %d: %v status=%d same=%v", i, errs[i], statuses[i], tokens[i] == tokens[0])
		}
	}
	if got := hosttest.CountFamilyTokens(t, f.Pool, tn.RefreshToken); got != 2 {
		t.Fatalf("family has %d tokens, want 2 (one rotation row)", got)
	}
	row, err := db.New(f.Pool).GetRefreshTokenByHash(t.Context(), refreshmint.HashOf(tn.RefreshToken))
	if err != nil {
		t.Fatal(err)
	}
	if replays := int(row.GraceReplays); replays != refreshtoken.MaxGraceReplays {
		t.Fatalf("replay counter %d, want exactly %d", replays, refreshtoken.MaxGraceReplays)
	}
}

// More simultaneous presentations than the budget: the extras are reuse. How many of
// the first answered before the revocation is a race, but never more than the budget
// allows, and the family is dead afterwards.
func TestHTTP_Refresh_ConcurrentOverrunNeverExceedsTheBudget(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureGrace(t, clock.Now, false, hosttest.HTTPGrace)
	tn := f.RegisterAndLogin(t, "grace-over")
	const client = "198.51.100.50"
	const n = 2 * (1 + refreshtoken.MaxGraceReplays)

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	start := make(chan struct{})
	statuses := make([]int, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			statuses[i], _, errs[i] = f.RefreshFrom(ctx, client, tn.RefreshToken)
		})
	}
	close(start)
	wg.Wait()
	ok := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("presentation %d: %v", i, errs[i])
		}
		if statuses[i] == http.StatusOK {
			ok++
		} else if statuses[i] != http.StatusUnauthorized {
			t.Fatalf("presentation %d: status %d", i, statuses[i])
		}
	}
	if ok > 1+refreshtoken.MaxGraceReplays {
		t.Fatalf("%d presentations answered 200, at most %d are allowed", ok, 1+refreshtoken.MaxGraceReplays)
	}
	if got := f.RevokeReasonOf(t, tn.RefreshToken); got != "reuse_detected" {
		t.Fatalf("revoke reason %q, want reuse_detected after the overrun", got)
	}
}
