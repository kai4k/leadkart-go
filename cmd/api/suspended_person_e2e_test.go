//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:raw-sql-justified — counting the refresh families of a person and
//   reading the stored reset-attempt counter have no HTTP surface.

// Fix round 13, item 1: a globally suspended person is "no account" on every path
// that would give them a session or a credential, and lifting the suspension
// restores them. The cascade (families revoked asynchronously) is deliberately NOT
// started here: these tests prove the request paths refuse on their own.
package main

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f e2eFixture) suspend(t *testing.T, personID string) {
	t.Helper()
	if err := f.app.Commands.GlobalSuspendPerson.Handle(t.Context(), command.GlobalSuspendPersonCommand{
		PersonID: person.ID(personID), Reason: "e2e suspension",
	}); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	f.evictStamp(t, personID)
}

func (f e2eFixture) lift(t *testing.T, personID string) {
	t.Helper()
	if err := f.app.Commands.LiftPersonGlobalSuspension.Handle(t.Context(), command.LiftPersonGlobalSuspensionCommand{PersonID: person.ID(personID)}); err != nil {
		t.Fatalf("lift: %v", err)
	}
}

func (f e2eFixture) familyCount(t *testing.T, personID string) int {
	t.Helper()
	var n int
	if err := f.Pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.refresh_token_families WHERE person_id = $1`, personID).Scan(&n); err != nil {
		t.Fatalf("count families: %v", err)
	}
	return n
}

func TestE2E_SuspendedPerson_CannotLogInOrRefresh_AndLiftRestores(t *testing.T) {
	f := newE2EFixture(t) // no stamp/revocation cascade: the paths must refuse by themselves
	owner := f.registerAndLogin(t, "suspme")
	m := f.createMember(t, owner, "banned")
	pair := f.loginPair(t, m.email, m.password) // a session that exists BEFORE the suspension
	before := f.familyCount(t, m.personID)

	f.suspend(t, m.personID)

	// Login with the CORRECT password: 403 account_suspended (web contract A-2), no new family.
	r := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.email, Password: m.password, DeviceLabel: "banned"})
	if r.status != http.StatusForbidden || decodeError(t, r.body).Error != ports.ErrCodeAccountSuspended {
		t.Fatalf("suspended login: %d %s, want 403 account_suspended", r.status, r.body)
	}
	// With a WRONG password the same person is the ordinary 401: the code is only ever
	// given to someone who proved the password.
	if w := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.email, Password: "Wrong-Password-1!", DeviceLabel: "banned"}); w.status != http.StatusUnauthorized || decodeError(t, w.body).Error != ports.ErrCodeInvalidCredentials {
		t.Fatalf("suspended person, wrong password: %d %s, want 401 invalid_credentials", w.status, w.body)
	}
	if got := f.familyCount(t, m.personID); got != before {
		t.Fatalf("families %d -> %d: a suspended login must not open one", before, got)
	}

	// Refresh with the token of the session that existed before: 401.
	if r := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken}); r.status != http.StatusUnauthorized {
		t.Fatalf("suspended refresh: %d %s, want 401", r.status, r.body)
	}

	// Lifting restores sign-in with the ORIGINAL password.
	f.lift(t, m.personID)
	if r := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.email, Password: m.password, DeviceLabel: "back"}); r.status != http.StatusOK {
		t.Fatalf("login after the lift: %d %s, want 200", r.status, r.body)
	}
}
