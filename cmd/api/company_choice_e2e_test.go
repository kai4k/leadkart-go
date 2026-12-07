//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(), the two racers' too (they are
// joined before the test returns).
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock (the expiry test
// moves a wall clock forward); no time-dependent logic of the test's own.

package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079: one person, one login, Active in several companies. A right password of a person
// Active in more than one open company answers 403 company_choice_required with a short-lived
// token; POST /auth/login/companies lists what it offers and POST /auth/login/company exchanges
// it for a session in the company chosen.

// twoCompanies is a person Active in two companies on one login: zeta (A) and alpha (B), so B is
// listed first (by name, case-insensitive).
type twoCompanies struct {
	a, b        registeredTenant
	person      createdMember // the person and their membership in A
	membershipB string
}

// activeInTwo builds the person: a member of A is switched off (Active nowhere), B adds the same
// email (the person joins B with B's password), then A activates them again. The activation keeps
// the login, as the person is Active in B (person_existed, no temporary password).
func (f e2eFixture) activeInTwo(t *testing.T) twoCompanies {
	t.Helper()
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "twoco")
	f.wantStatus(t, "switch off in A", f.switchOff(t, a.AccessToken, m.membershipID), http.StatusOK)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: m.password, FirstName: "Two", LastName: "Companies"})
	f.wantStatus(t, "B adds the same person", r, http.StatusCreated)
	inB := decodeInto[ports.CreateUserResponse](t, r.body)
	if inB.PersonID != m.personID {
		t.Fatalf("B's member is person %s, want the same person %s", inB.PersonID, m.personID)
	}
	got := f.activatedOne(t, a.AccessToken, m.membershipID)
	if !got.PersonExisted || got.TemporaryPassword != "" {
		t.Fatalf("activation in A: person_existed %v, temporary password of %d characters; want true and none (Active in B)",
			got.PersonExisted, len(got.TemporaryPassword))
	}
	return twoCompanies{a: a, b: b, person: m, membershipB: inB.MembershipID}
}

// choiceRequired signs in and wants the 403 company_choice_required with B then A.
func (f e2eFixture) choiceRequired(t *testing.T, w twoCompanies) ports.CompanyChoiceRequiredProblem {
	t.Helper()
	r := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: w.person.email, Password: w.person.password, DeviceLabel: "e2e"})
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("login of a person Active in two companies: %d %s, want 403 company_choice_required", r.status, r.body)
	}
	got := decodeInto[ports.CompanyChoiceRequiredProblem](t, r.body)
	want := []ports.CompanyOptionDto{
		{MembershipID: w.membershipB, TenantID: w.b.TenantID, CompanyName: "alpha"},
		{MembershipID: w.person.membershipID, TenantID: w.a.TenantID, CompanyName: "zeta"},
	}
	if got.CompanyChoiceToken == "" || len(got.Companies) != 2 || got.Companies[0] != want[0] || got.Companies[1] != want[1] {
		t.Fatalf("choice %+v, want a token and %+v", got, want)
	}
	return got
}

// capabilitiesTenant is the company an access token is in.
func (f e2eFixture) capabilitiesTenant(t *testing.T, token string) string {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", token, nil)
	f.wantStatus(t, "capabilities", r, http.StatusOK)
	return decodeInto[ports.CapabilitiesDto](t, r.body).TenantID
}

func TestE2E_CompanyChoice_FullFlow(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	choice := f.choiceRequired(t, w)

	r := f.postJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: choice.CompanyChoiceToken})
	f.wantStatus(t, "list the companies", r, http.StatusOK)
	list := decodeInto[ports.CompanyChoiceListResponse](t, r.body)
	if len(list.Companies) != 2 || list.Companies[0] != choice.Companies[0] || list.Companies[1] != choice.Companies[1] || !list.ExpiresAt.Equal(choice.ExpiresAt) {
		t.Fatalf("list %+v, want the login's %+v until %v", list, choice.Companies, choice.ExpiresAt)
	}

	// a membership the token did not offer: 422 errors.membership_id ["not_offered"]
	r = f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: ids.NewV7().String()})
	var refused struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	if r.status != http.StatusUnprocessableEntity || json.Unmarshal(r.body, &refused) != nil || refused.Error != ports.ErrCodeValidationFailed ||
		len(refused.Errors["membership_id"]) != 1 || refused.Errors["membership_id"][0] != ports.FieldCodeNotOffered {
		t.Fatalf("a membership not offered: %d %s, want 422 validation_failed membership_id not_offered", r.status, r.body)
	}

	r = f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.person.membershipID, DeviceLabel: "e2e"})
	f.wantStatus(t, "choose A", r, http.StatusOK)
	session := decodeInto[ports.LoginResponse](t, r.body)
	// review T4-6 M1: the token is used once; M2: the listing refuses it too
	for what, again := range map[string]httpResp{
		"choose again": f.postJSON(t, "/api/v1/auth/login/company",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.membershipB, DeviceLabel: "e2e"}),
		"list again": f.postJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: choice.CompanyChoiceToken}),
	} {
		if again.status != http.StatusUnauthorized || errCodeOf(again) != ports.ErrCodeCompanyChoiceExpired {
			t.Errorf("%s with the used token: %d %s, want 401 company_choice_expired", what, again.status, again.body)
		}
	}
	if got := f.capabilitiesTenant(t, session.AccessToken); got != w.a.TenantID {
		t.Fatalf("the chosen session is in %s, want A %s", got, w.a.TenantID)
	}
	// the session stays in the company it was opened in
	r = f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: session.RefreshToken})
	f.wantStatus(t, "refresh", r, http.StatusOK)
	if got := f.capabilitiesTenant(t, decodeInto[ports.LoginResponse](t, r.body).AccessToken); got != w.a.TenantID {
		t.Fatalf("the refreshed session is in %s, want A %s", got, w.a.TenantID)
	}
}

// Review T4-6 M1: two choices with one token at the same instant open one session; the other is
// refused as expired (the person row orders them, never a deadlock or a 500).
func TestE2E_CompanyChoice_ConcurrentReplayOpensOneSession(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	choice := f.choiceRequired(t, w)

	res := make([]httpResp, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, id := range []string{w.person.membershipID, w.membershipB} {
		wg.Go(func() {
			<-start
			res[i], errs[i] = f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login/company", "",
				ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: id, DeviceLabel: "e2e"}, nil)
		})
	}
	close(start)
	wg.Wait()
	won := 0
	for i, r := range res {
		switch {
		case errs[i] != nil:
			t.Fatalf("racer %d: %v", i, errs[i])
		case r.status == http.StatusOK:
			won++
		case r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeCompanyChoiceExpired:
			t.Errorf("racer %d: %d %s, want 200 or 401 company_choice_expired", i, r.status, r.body)
		}
	}
	if won != 1 {
		t.Fatalf("%d choices opened a session, want exactly one", won)
	}
}

// Review T4-6 M2: the listing checks the token like the choice does. A password change since the
// token was issued lists nothing: 401 company_choice_expired, the choice's own answer.
func TestE2E_CompanyChoice_PasswordChangeExpiresTheListing(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	session := f.chooseCompany(t, w, w.person.membershipID)
	stale := f.choiceRequired(t, w) // issued under the session just opened, then the password changes
	f.wantStatus(t, "change the password", f.authedJSON(t, http.MethodPost, "/api/v1/auth/change-password", session.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: w.person.password, NewPassword: "Another-Pass-2026!" + w.person.personID[:8]}), http.StatusNoContent)

	for what, r := range map[string]httpResp{
		"list": f.postJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: stale.CompanyChoiceToken}),
		"choose": f.postJSON(t, "/api/v1/auth/login/company",
			ports.CompanyChoiceRequest{CompanyChoiceToken: stale.CompanyChoiceToken, MembershipID: w.person.membershipID}),
	} {
		if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeCompanyChoiceExpired {
			t.Errorf("%s after a password change: %d %s, want 401 company_choice_expired", what, r.status, r.body)
		}
	}
}

func TestE2E_CompanyChoice_ExpiredToken(t *testing.T) {
	clock := &wallClock{}
	f := newE2EFixtureAt(t, clock.now)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	choice := f.choiceRequired(t, w)

	clock.advance(6 * time.Minute)
	for what, r := range map[string]httpResp{
		"list": f.postJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: choice.CompanyChoiceToken}),
		"choose": f.postJSON(t, "/api/v1/auth/login/company",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.person.membershipID}),
	} {
		if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeCompanyChoiceExpired {
			t.Errorf("%s six minutes on: %d %s, want 401 company_choice_expired", what, r.status, r.body)
		}
	}
}

// Task 5 (ADR 0079): activating a member whose person is Active in another company keeps their
// login: person_existed, no temporary password, and the same password now offers both companies.
func TestE2E_Activations_PersonActiveElsewhereKeepsTheirLogin(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t) // asserts person_existed and no temporary password
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	if choice := f.choiceRequired(t, w); len(choice.Companies) != 2 {
		t.Fatalf("the kept login offers %d companies, want both", len(choice.Companies))
	}
}

// Task 4 (ADR 0079): switching off a member whose person is Active in another company keeps
// their credential, even a temporary one: the same password signs straight in to the other
// company (the only one left), still to be changed.
func TestE2E_SwitchOff_KeepsTheLoginOfAPersonActiveElsewhere(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t) // the password B set is temporary: must change at first sign-in
	f.wantStatus(t, "switch off in B", f.switchOff(t, w.b.AccessToken, w.membershipB), http.StatusOK)

	login := f.rawLogin(t, w.person.email, w.person.password)
	if !login.MustChangePassword {
		t.Fatal("the temporary password lost its must-change flag")
	}
	if got := f.capabilitiesTenant(t, login.AccessToken); got != w.a.TenantID {
		t.Fatalf("signed in to %s, want A %s (the only company left)", got, w.a.TenantID)
	}
}

// chooseCompany signs the person in again and chooses membershipID from the choice.
func (f e2eFixture) chooseCompany(t *testing.T, w twoCompanies, membershipID string) ports.LoginResponse {
	t.Helper()
	choice := f.choiceRequired(t, w)
	r := f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: membershipID, DeviceLabel: "e2e"})
	f.wantStatus(t, "choose "+membershipID, r, http.StatusOK)
	return decodeInto[ports.LoginResponse](t, r.body)
}

// Fix round 1, I1 (ADR 0079 F1 as amended): a departure always cancels the departing company's
// pending email-change request (it belongs to the company it was asked in); only the temporary
// password, person-wide, stays while the person is Active in another company, and so does that
// company's session.
func TestE2E_SwitchOff_CancelsTheDepartingCompanysRequestOfAPersonActiveElsewhere(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inA := f.chooseCompany(t, w, w.person.membershipID)
	req := f.askEmailChange(t, inA.AccessToken, freshAddress("moving"))
	inB := f.chooseCompany(t, w, w.membershipB) // one device at a time: A's session ends here
	// the person holds a temporary password again (a must-change credential with a lifetime)
	if _, err := f.Pool.Exec(t.Context(), `UPDATE identity.persons SET must_change_password = true,
		temporary_password_expires_at = now() + interval '1 day' WHERE id = $1`, w.person.personID); err != nil {
		t.Fatal(err)
	}

	f.wantStatus(t, "switch off in A", f.switchOff(t, w.a.AccessToken, w.person.membershipID), http.StatusOK)

	if state, cause := f.storedRequest(t, req.ID); state != "cancelled" || cause != "requester_left" {
		t.Errorf("A's request after the switch-off: %s %s, want cancelled requester_left", state, cause)
	}
	r := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: inB.RefreshToken})
	f.wantStatus(t, "B's session refreshes", r, http.StatusOK)
	if got := f.capabilitiesTenant(t, decodeInto[ports.LoginResponse](t, r.body).AccessToken); got != w.b.TenantID {
		t.Errorf("B's refreshed session is in %s, want B %s", got, w.b.TenantID)
	}
	if login := f.rawLogin(t, w.person.email, w.person.password); !login.MustChangePassword {
		t.Error("the temporary password lost its must-change flag")
	}
}
