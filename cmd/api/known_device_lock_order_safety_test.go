//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the lock waits are bounded
// by the deadlock detector (1 s) and an explicit 10 s deadline.
//
// arch-test:raw-sql-reason — the tests hold a login row's lock exactly as a stranger's registration
// does, and drop one trust row; which locks a session takes, and in which order, is the contract and no
// adapter exposes it.
// Safety layer: the lock order two concurrent sign-ins take, held with real row locks.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Review F7 fix wave 1, N1: every login-row lock of a session transaction is taken in membership order, so a
// stranger's registration, which locks the logins in that order, never deadlocks with a session. Each test
// below plays the registration on one path of the session: it holds the lower login's row, waits until the
// session queues on a row lock, then asks for the higher login's row. A session holding the higher row (or
// reading it first) while it waits for the lower crosses the registration, and Postgres answers 40P01 to one of
// them; with the order fixed the session queues holding no login row and both finish.
//
// crossingRegistration runs session while a registration of lo then hi crosses it, and answers its response.
func crossingRegistration(t *testing.T, f e2eFixture, lo, hi string, session func() httpResp) httpResp {
	t.Helper()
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
	go func() { answered <- session() }()

	// arch-test:wait-justified — bounded poll (10 s) for the session to queue on the row lock; no event to wait on
	deadline := time.Now().Add(10 * time.Second)
	for {
		var queued int
		if err := f.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> $1 AND query LIKE '%membership_logins%'`, backend).Scan(&queued); err != nil {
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
	return got
}

// One-step sign-in: MIXED when the person holds two logins with different passwords and the browser is trusted
// on one only (its right password counts on the browser's rows; the other login counts on its own).
func TestSafety_KnownBrowser_AMixedSessionLocksLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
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
		resp, err := f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: m.email, Password: loPassword, DeviceLabel: "lock-order"}, h)
		if err != nil {
			return httpResp{status: -1, body: []byte(err.Error())}
		}
		return resp
	}
	first := signIn("", "198.51.100.81")
	f.wantStatus(t, "the first sign-in with the lower login's password", first, http.StatusOK)
	var opened ports.LoginResponse
	if err := json.Unmarshal(first.body, &opened); err != nil || opened.DeviceToken == "" {
		t.Fatalf("the first sign-in answered no device_token: %v", err)
	}
	got := crossingRegistration(t, f, lo, hi, func() httpResp { return signIn(opened.DeviceToken, "198.51.100.82") })
	f.wantStatus(t, "the known browser's mixed sign-in once the registration is done", got, http.StatusOK)
}

// The second step of a challenge that offered two companies, with the browser trusted on the lower login only:
// the success clear writes the higher login's own row, the re-proof reads both in company-name order.
func TestSafety_KnownBrowser_AMixedSecondStepLocksLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	two := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, two.person.email)
	identitytest.SettlePassword(t, f.Pool, two.person.email)
	secret := seedFactor(t, w, two.person.personID)
	addr, err := email.New(two.person.email)
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := two.person.membershipID, two.membershipB
	if hi < lo {
		lo, hi = hi, lo
	}

	// A first full sign-in (password, second step, company choice) trusts the browser on both logins.
	step := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{
		MfaToken: f.mfaChallenge(t, two.person.email, two.person.password, ports.ErrCodeMfaRequired), Code: totpAt(t, secret, time.Now()),
	})
	if step.status != http.StatusForbidden || errCodeOf(step) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the first second step = %d %s, want 403 company_choice_required", step.status, step.body)
	}
	chosen := f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{
		CompanyChoiceToken: decodeInto[ports.CompanyChoiceRequiredProblem](t, step.body).CompanyChoiceToken, MembershipID: two.person.membershipID,
	})
	f.wantStatus(t, "the first company choice", chosen, http.StatusOK)
	token := decodeInto[ports.LoginResponse](t, chosen.body).DeviceToken
	if token == "" {
		t.Fatal("the first sign-in answered no device_token")
	}
	if _, ok := w.Issuer.VerifyDeviceToken(addr, token); !ok {
		t.Fatal("the answered device_token does not verify")
	}
	dropTrust(t, f, hi) // the browser stays trusted on the lower login only

	r := f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: two.person.email, Password: two.person.password, DeviceLabel: "e2e"}, map[string]string{ports.DeviceTokenHeader: token})
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeMfaRequired {
		t.Fatalf("the known browser's password step = %d %s, want 403 mfa_required", r.status, r.body)
	}
	bound := decodeInto[ports.MfaChallengeProblem](t, r.body).MfaToken
	code := totpAt(t, secret, time.Now().Add(30*time.Second))
	got := crossingRegistration(t, f, lo, hi, func() httpResp {
		resp, err := f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login/mfa", "",
			ports.MfaCodeRequest{MfaToken: bound, Code: code}, map[string]string{ports.DeviceTokenHeader: token})
		if err != nil {
			return httpResp{status: -1, body: []byte(err.Error())}
		}
		return resp
	})
	if got.status != http.StatusForbidden || errCodeOf(got) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the second step = %d %s, want 403 company_choice_required once the registration is done", got.status, got.body)
	}
}

// The company choice: the target's re-read, then the offered logins in company-name order. The company named
// first is the higher login here (it joined the person later), and it is the one chosen.
func TestSafety_CompanyChoice_LocksLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil)
	two := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, two.person.email)
	identitytest.SettlePassword(t, f.Pool, two.person.email)
	lo, hi := two.person.membershipID, two.membershipB
	if hi < lo {
		t.Fatalf("company B's login %s is below A's %s: the test needs the company named first (alpha, B) to be the higher login", hi, lo)
	}
	choice := f.choiceRequired(t, two)
	got := crossingRegistration(t, f, lo, hi, func() httpResp {
		resp, err := f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login/company", "",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: hi}, nil)
		if err != nil {
			return httpResp{status: -1, body: []byte(err.Error())}
		}
		return resp
	})
	f.wantStatus(t, "the company choice once the registration is done", got, http.StatusOK)
}

// dropTrust deletes every browser's trust row of the login.
func dropTrust(t *testing.T, f e2eFixture, membershipID string) {
	t.Helper()
	tx, err := f.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
	tag, err := tx.Exec(t.Context(), `DELETE FROM identity.login_device_trust WHERE membership_id = $1`, membershipID)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("drop the trust on %s: %v, rows %d", membershipID, err, tag.RowsAffected())
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}
