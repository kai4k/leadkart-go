//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().

// Fix round 13, item 1: a globally suspended person is "no account" on every path
// that would give them a session or a credential, and lifting the suspension
// restores them. The cascade (families revoked asynchronously) is deliberately NOT
// started here: these tests prove the request paths refuse on their own.
package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_SuspendedPerson_CannotLogInOrRefresh_AndLiftRestores(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t) // no stamp/revocation cascade: the paths must refuse by themselves
	owner := f.RegisterAndLogin(t, "suspme")
	m := f.CreateMember(t, owner, "banned")
	pair := f.LoginPair(t, m.Email, m.Password) // a session that exists BEFORE the suspension
	before := f.FamilyCount(t, m.PersonID)

	f.Suspend(t, m.PersonID)

	// Login with the CORRECT password: 403 account_suspended (web contract A-2), no new family.
	r := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "banned"})
	if r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeAccountSuspended {
		t.Fatalf("suspended login: %d %s, want 403 account_suspended", r.Status, r.Body)
	}
	// With a WRONG password the same person is the ordinary 401: the code is only ever
	// given to someone who proved the password.
	if w := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: "Wrong-Password-1!", DeviceLabel: "banned"}); w.Status != http.StatusUnauthorized || hosttest.DecodeError(t, w.Body).Error != ports.ErrCodeInvalidCredentials {
		t.Fatalf("suspended person, wrong password: %d %s, want 401 invalid_credentials", w.Status, w.Body)
	}
	if got := f.FamilyCount(t, m.PersonID); got != before {
		t.Fatalf("families %d -> %d: a suspended login must not open one", before, got)
	}

	// Refresh with the token of the session that existed before: 401.
	if r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken}); r.Status != http.StatusUnauthorized {
		t.Fatalf("suspended refresh: %d %s, want 401", r.Status, r.Body)
	}

	// Lifting restores sign-in with the ORIGINAL password.
	f.Lift(t, m.PersonID)
	if r := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "back"}); r.Status != http.StatusOK {
		t.Fatalf("login after the lift: %d %s, want 200", r.Status, r.Body)
	}
}
