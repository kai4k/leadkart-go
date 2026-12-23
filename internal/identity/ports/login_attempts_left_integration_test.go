//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses context.WithTimeout(90s)
//   internally; per-request HTTP uses t.Context().
//

// Web contract A-3 through the real public chain: a refused sign-in says how many
// tries are left before the pause, and says it the same way for every kind of address.
package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Login_RefusalCountsDownTheTriesLeftForEveryAddressKind(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	for _, k := range hosttest.SeedLoginKinds(t, f) {
		for i := range person.MaxFailedLogins - 1 {
			r := f.LoginAs(t, k, "Wrong-Password-1!")
			if r.Status != http.StatusUnauthorized {
				t.Fatalf("%s, attempt %d: %d %s, want 401", k.Name, i+1, r.Status, r.Body)
			}
			if got, want := hosttest.DecodeError(t, r.Body).AttemptsLeft, person.MaxFailedLogins-1-i; got != want {
				t.Fatalf("%s, attempt %d: attempts_left = %d, want %d (%s)", k.Name, i+1, got, want, r.Body)
			}
		}
	}
}

// Review RG1-C1 on the real chain: for a person with no membership a right password
// counts like a wrong one, so the countdown never restarts, and the right password on
// the tenth try is the 423 a wrong one gets.
func TestHTTP_Login_NoMembershipRightPasswordCountsLikeAWrongOne(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	var k hosttest.LoginKind
	for _, c := range hosttest.SeedLoginKinds(t, f) {
		if c.Name == "no membership" {
			k = c
		}
	}
	for i := range person.MaxFailedLogins - 1 {
		password := "Wrong-Password-1!"
		if i%3 == 2 {
			password = k.Password
		}
		r := f.LoginAs(t, k, password)
		if got, want := hosttest.DecodeError(t, r.Body).AttemptsLeft, person.MaxFailedLogins-1-i; r.Status != http.StatusUnauthorized || got != want {
			t.Fatalf("attempt %d: %d attempts_left %d (%s), want 401 with %d", i+1, r.Status, got, r.Body, want)
		}
	}
	if r := f.LoginAs(t, k, k.Password); r.Status != http.StatusLocked {
		t.Fatalf("right password on the threshold attempt: %d %s, want 423", r.Status, r.Body)
	}
}

// An address that is not an email never reaches a counter; it is told the countdown
// of a first attempt, which is what any address shows before its first failure.
func TestHTTP_Login_MalformedEmailIsToldAFirstAttemptCountdown(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	k := hosttest.LoginKind{Name: "malformed", Email: "not-an-email", Password: "x", Xff: "198.51.100.31"}
	for range 3 {
		r := f.LoginAs(t, k, "Wrong-Password-1!")
		if r.Status != http.StatusUnauthorized || hosttest.DecodeError(t, r.Body).AttemptsLeft != person.MaxFailedLogins-1 {
			t.Fatalf("malformed email: %d %s, want 401 with attempts_left %d", r.Status, r.Body, person.MaxFailedLogins-1)
		}
	}
}

// A person who is deactivated, or globally suspended, and proves the password is told
// so (web contract A-2) on the real chain too; a wrong password is the ordinary 401.
func TestHTTP_Login_TerminalPersonWithTheRightPasswordIsToldAccountSuspended(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	for _, k := range hosttest.SeedLoginKinds(t, f) {
		if k.Name != "deactivated" && k.Name != "suspended" {
			continue
		}
		wrong := f.LoginAs(t, k, "Wrong-Password-1!")
		if wrong.Status != http.StatusUnauthorized || hosttest.DecodeError(t, wrong.Body).Error != ports.ErrCodeInvalidCredentials {
			t.Fatalf("%s, wrong password: %d %s, want 401 invalid_credentials", k.Name, wrong.Status, wrong.Body)
		}
		right := f.LoginAs(t, k, k.Password)
		if right.Status != http.StatusForbidden || hosttest.DecodeError(t, right.Body).Error != ports.ErrCodeAccountSuspended {
			t.Fatalf("%s, right password: %d %s, want 403 account_suspended", k.Name, right.Status, right.Body)
		}
	}
}
