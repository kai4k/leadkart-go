//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// twoCompanies is a person Active in two companies whose two logins hold the same password: zeta
// (A) and alpha (B), so B is listed first (by name, case-insensitive).
type twoCompanies struct {
	A, B        RegisteredTenant
	Person      CreatedMember // the person and their membership in A
	MembershipB string
}

// activeInTwo builds the person: A adds a member, then B adds the same email and types the same
// password. The person joins B with a login of B's own (holding the password B typed); A's login
// is untouched, so the one password proves both companies.
func (f HTTPFixture) ActiveInTwo(t *testing.T) twoCompanies {
	t.Helper()
	a := f.RegisterAndLogin(t, "zeta")
	b := f.RegisterAndLogin(t, "alpha")
	m := f.CreateMember(t, a, "twoco")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.Email, Password: m.Password, FirstName: "Two", LastName: "Companies"})
	f.WantStatus(t, "B adds the same person", r, http.StatusCreated)
	inB := DecodeInto[ports.CreateUserResponse](t, r.Body)
	if inB.PersonID != m.PersonID {
		t.Fatalf("B's member is person %s, want the same person %s", inB.PersonID, m.PersonID)
	}
	return twoCompanies{A: a, B: b, Person: m, MembershipB: inB.MembershipID}
}

// choiceRequired signs in and wants the 403 company_choice_required with B then A.
func (f HTTPFixture) ChoiceRequired(t *testing.T, w twoCompanies) ports.CompanyChoiceRequiredProblem {
	t.Helper()
	r := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: w.Person.Email, Password: w.Person.Password, DeviceLabel: "http"})
	if r.Status != http.StatusForbidden || ErrCodeOf(r) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("login of a person Active in two companies: %d %s, want 403 company_choice_required", r.Status, r.Body)
	}
	got := DecodeInto[ports.CompanyChoiceRequiredProblem](t, r.Body)
	want := []ports.CompanyOptionDto{
		{MembershipID: w.MembershipB, TenantID: w.B.TenantID, CompanyName: "alpha"},
		{MembershipID: w.Person.MembershipID, TenantID: w.A.TenantID, CompanyName: "zeta"},
	}
	if got.CompanyChoiceToken == "" || len(got.Companies) != 2 || got.Companies[0] != want[0] || got.Companies[1] != want[1] {
		t.Fatalf("choice %+v, want a token and %+v", got, want)
	}
	return got
}

// capabilitiesTenant is the company an access token is in.
func (f HTTPFixture) CapabilitiesTenant(t *testing.T, token string) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", token, nil)
	f.WantStatus(t, "capabilities", r, http.StatusOK)
	return DecodeInto[ports.CapabilitiesDto](t, r.Body).TenantID
}

// chooseCompany signs the person in again and chooses membershipID from the choice.
func (f HTTPFixture) ChooseCompany(t *testing.T, w twoCompanies, membershipID string) ports.LoginResponse {
	t.Helper()
	choice := f.ChoiceRequired(t, w)
	r := f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: membershipID, DeviceLabel: "http"})
	f.WantStatus(t, "choose "+membershipID, r, http.StatusOK)
	return DecodeInto[ports.LoginResponse](t, r.Body)
}
