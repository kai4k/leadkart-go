//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses context.WithTimeout(90s)
//   internally; per-request HTTP uses t.Context().
//
// arch-test:raw-sql-justified — the account kinds a login can meet (deactivated,
//   suspended) have no HTTP path in this module; seedLoginKinds sets them by UPDATE.

// Web contract A-3 through the real public chain: a refused sign-in says how many
// tries are left before the pause, and says it the same way for every kind of address.
package main

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_Login_RefusalCountsDownTheTriesLeftForEveryAddressKind(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	for _, k := range seedLoginKinds(t, f) {
		for i := range person.MaxFailedLogins - 1 {
			r := f.loginAs(t, k, "Wrong-Password-1!")
			if r.status != http.StatusUnauthorized {
				t.Fatalf("%s, attempt %d: %d %s, want 401", k.name, i+1, r.status, r.body)
			}
			if got, want := decodeError(t, r.body).AttemptsLeft, person.MaxFailedLogins-1-i; got != want {
				t.Fatalf("%s, attempt %d: attempts_left = %d, want %d (%s)", k.name, i+1, got, want, r.body)
			}
		}
	}
}

// An address that is not an email never reaches a counter; it is told the countdown
// of a first attempt, which is what any address shows before its first failure.
func TestE2E_Login_MalformedEmailIsToldAFirstAttemptCountdown(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	k := loginKind{name: "malformed", email: "not-an-email", password: "x", xff: "198.51.100.31"}
	for range 3 {
		r := f.loginAs(t, k, "Wrong-Password-1!")
		if r.status != http.StatusUnauthorized || decodeError(t, r.body).AttemptsLeft != person.MaxFailedLogins-1 {
			t.Fatalf("malformed email: %d %s, want 401 with attempts_left %d", r.status, r.body, person.MaxFailedLogins-1)
		}
	}
}

// A person who is deactivated, or globally suspended, and proves the password is told
// so (web contract A-2) on the real chain too; a wrong password is the ordinary 401.
func TestE2E_Login_TerminalPersonWithTheRightPasswordIsToldAccountSuspended(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	for _, k := range seedLoginKinds(t, f) {
		if k.name != "deactivated" && k.name != "suspended" {
			continue
		}
		wrong := f.loginAs(t, k, "Wrong-Password-1!")
		if wrong.status != http.StatusUnauthorized || decodeError(t, wrong.body).Error != ports.ErrCodeInvalidCredentials {
			t.Fatalf("%s, wrong password: %d %s, want 401 invalid_credentials", k.name, wrong.status, wrong.body)
		}
		right := f.loginAs(t, k, k.password)
		if right.status != http.StatusForbidden || decodeError(t, right.body).Error != ports.ErrCodeAccountSuspended {
			t.Fatalf("%s, right password: %d %s, want 403 account_suspended", k.name, right.status, right.body)
		}
	}
}
