//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// joinedTwo is a member of A (zeta) whom B (alpha) adds, typing another password, while they are
// Active in A: they join B with a login of B's own holding what B typed (to be changed); A's
// login is untouched. Each password proves its own company only.
func (f HTTPFixture) JoinedTwo(t *testing.T) (twoCompanies, string) {
	t.Helper()
	a := f.RegisterAndLogin(t, "zeta")
	b := f.RegisterAndLogin(t, "alpha")
	m := f.CreateMember(t, a, "multi")
	typed := "Typed-By-B-2026!" + m.PersonID[:8]
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.Email, Password: typed, FirstName: "Multi", LastName: "Company"})
	f.WantStatus(t, "B adds a person Active in A", r, http.StatusCreated)
	inB := DecodeInto[ports.CreateUserResponse](t, r.Body)
	if inB.PersonID != m.PersonID {
		t.Fatalf("B's member: person %s, want A's person %s", inB.PersonID, m.PersonID)
	}
	return twoCompanies{A: a, B: b, Person: m, MembershipB: inB.MembershipID}, typed
}

// switchCompany posts the switch with the access token of the session switched from.
func (f HTTPFixture) SwitchCompany(t *testing.T, token, membershipID string) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/company-switches", token, ports.SwitchCompanyRequest{MembershipID: membershipID})
}

// wantFieldRefused asserts a 422 validation_failed whose errors[field] is exactly [code].
func (f HTTPFixture) WantFieldRefused(t *testing.T, what string, r HttpResp, field, code string) {
	t.Helper()
	var refused struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	if r.Status != http.StatusUnprocessableEntity || json.Unmarshal(r.Body, &refused) != nil || refused.Error != ports.ErrCodeValidationFailed ||
		len(refused.Errors[field]) != 1 || refused.Errors[field][0] != code {
		t.Fatalf("%s: %d %s, want 422 validation_failed %s %s", what, r.Status, r.Body, field, code)
	}
}

// afterADeparture refreshes the session in B and signs the person in with their password (one
// company left, so straight in), and answers the company of each.
func (f HTTPFixture) AfterADeparture(t *testing.T, w twoCompanies, inB ports.LoginResponse) (refreshed, signedIn string) {
	t.Helper()
	r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: inB.RefreshToken})
	f.WantStatus(t, "B's session refreshes", r, http.StatusOK)
	refreshed = f.CapabilitiesTenant(t, DecodeInto[ports.LoginResponse](t, r.Body).AccessToken)
	return refreshed, f.CapabilitiesTenant(t, f.RawLogin(t, w.Person.Email, w.Person.Password).AccessToken)
}
