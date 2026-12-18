//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the lock waits are bounded
// by the deadlock detector (1 s) and an explicit 10 s deadline.
//
// arch-test:wait-justified — the test waits for the session transaction to queue on a row lock held by
// the test's own transaction (polls pg_stat_activity, 10 ms, 10 s deadline); there is no event to wait on.
//
// arch-test:raw-sql-justified — the test holds a login row's lock exactly as a stranger's registration
// does; which locks a session takes, and in which order, is the contract and no adapter exposes it.

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Review F7 fix wave 1, N1: a known browser's one-step sign-in is MIXED when the person holds two logins with
// different passwords and the browser is trusted on one only (its right password counts on the browser's rows;
// the other login counts on its own). Every login-row lock of the session transaction is taken in membership
// order, so a stranger's registration, which locks the two logins in that order, never deadlocks with it.
//
// The test plays the registration: it holds the lower login's row, waits until the session queues on a row
// lock, then asks for the higher login's row. With the session holding the higher row first (the old order:
// the revert of the untrusted login, then the target's re-read), the two cross and Postgres answers 40P01
// to one of them; with the order fixed the session queues holding no login row and both finish.
func TestE2E_KnownBrowser_AMixedSessionLocksLoginsInMembershipOrder(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	a := f.registerAndLogin(t, "lockorda")
	b := f.registerAndLogin(t, "lockordb")
	m := f.createMember(t, a, "lockord")
	const passwordB = "Other-Company-Pass-2026!"
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: passwordB, FirstName: "Lock", LastName: "Order"})
	f.wantStatus(t, "B adds the same person with a password of its own", r, http.StatusCreated)
	membershipB := decodeInto[ports.CreateUserResponse](t, r.body).MembershipID
	identitytest.ClearMustChangePassword(t, f.Pool, m.email)
	identitytest.SettlePassword(t, f.Pool, m.email)

	lo, hi, loPassword := m.membershipID, membershipB, m.password
	if hi < lo {
		lo, hi, loPassword = hi, lo, passwordB
	}
	signIn := func(token, forwarded string) httpResp {
		h := map[string]string{"X-Forwarded-For": forwarded}
		if token != "" {
			h[ports.DeviceTokenHeader] = token
		}
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: m.email, Password: loPassword, DeviceLabel: "lock-order"}, h)
	}
	first := signIn("", "198.51.100.81")
	f.wantStatus(t, "the first sign-in with the lower login's password", first, http.StatusOK)
	var opened ports.LoginResponse
	if err := json.Unmarshal(first.body, &opened); err != nil || opened.DeviceToken == "" {
		t.Fatalf("the first sign-in answered no device_token: %v", err)
	}

	ctx := t.Context()
	deadlocks := func() int {
		t.Helper()
		var n int
		if err := f.Pool.QueryRow(ctx, `SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := deadlocks()
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, ctx, tx)
	const lockLogin = `SELECT 1 FROM identity.membership_logins WHERE membership_id = $1 FOR NO KEY UPDATE`
	if _, err := tx.Exec(ctx, lockLogin, lo); err != nil {
		t.Fatalf("the registration's first row (the lower login): %v", err)
	}
	var backend int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}

	answered := make(chan httpResp, 1)
	go func() { // the known browser's second sign-in: mixed, trusted on lo, untrusted on hi
		r, err := f.tryDo(ctx, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: m.email, Password: loPassword, DeviceLabel: "lock-order"},
			map[string]string{"X-Forwarded-For": "198.51.100.82", ports.DeviceTokenHeader: opened.DeviceToken})
		if err != nil {
			r = httpResp{status: -1, body: []byte(err.Error())}
		}
		answered <- r
	}()

	// arch-test:wait-justified — bounded poll (10 s) for the session to queue on the row lock; no event to wait on
	deadline := time.Now().Add(10 * time.Second)
	for {
		var queued int
		if err := f.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND pid <> $1 AND query LIKE '%membership_logins%'`, backend).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session never queued on the held login row")
		}
		time.Sleep(10 * time.Millisecond) // arch-test:wait-justified — poll interval inside the deadline-bounded loop
	}
	// The registration's second row.
	if _, err := tx.Exec(ctx, lockLogin, hi); err != nil {
		if pg.IsDeadlock(err) {
			t.Fatalf("the registration deadlocked with the session (40P01): %v", err)
		}
		t.Fatalf("the registration's second row (the higher login): %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-answered
	if n := deadlocks() - before; n != 0 {
		t.Fatalf("Postgres detected %d deadlock(s) (40P01) between the session and the registration; the session answered %d", n, got.status)
	}
	if got.status != http.StatusOK || strings.Contains(string(got.body), "deadlock") {
		t.Fatalf("the session = %d %s, want 200 once the registration is done", got.status, got.body)
	}
}
