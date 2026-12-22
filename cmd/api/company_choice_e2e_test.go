//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(), the two racers' too (they are
// joined before the test returns).
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock (the expiry test
// moves a wall clock forward); no time-dependent logic of the test's own.

package main

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079 (amended 2026-12-09: a login is (company, email)): a right password that proves more
// than one open company answers 403 company_choice_required with a short-lived token;
// POST /auth/login/companies lists what it offers and POST /auth/login/company exchanges it for a
// session in the company chosen.

// twoCompanies is a person Active in two companies whose two logins hold the same password: zeta
// (A) and alpha (B), so B is listed first (by name, case-insensitive).
type twoCompanies struct {
	a, b        registeredTenant
	person      createdMember // the person and their membership in A
	membershipB string
}

// activeInTwo builds the person: A adds a member, then B adds the same email and types the same
// password. The person joins B with a login of B's own (holding the password B typed); A's login
// is untouched, so the one password proves both companies.
func (f e2eFixture) activeInTwo(t *testing.T) twoCompanies {
	t.Helper()
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "twoco")
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: m.password, FirstName: "Two", LastName: "Companies"})
	f.wantStatus(t, "B adds the same person", r, http.StatusCreated)
	inB := decodeInto[ports.CreateUserResponse](t, r.body)
	if inB.PersonID != m.personID {
		t.Fatalf("B's member is person %s, want the same person %s", inB.PersonID, m.personID)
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
	t.Parallel()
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
	f.wantFieldRefused(t, "a membership not offered", r, "membership_id", ports.FieldCodeNotOffered)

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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// ADR 0079 amendment (2026-12-09; F7 superseded): activating a member whose person is Active in
// another company issues this company's login a temporary password, as for anyone. The other
// company's login is untouched: its password now proves that company alone, and the temporary
// password proves A alone.
func TestE2E_Activations_ActiveElsewhereIssuesThisCompanysLogin(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	f.wantStatus(t, "switch off in A", f.switchOff(t, w.a.AccessToken, w.person.membershipID), http.StatusOK)
	got := f.activatedOne(t, w.a.AccessToken, w.person.membershipID)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("activation in A of a person Active in B: temporary password of %d characters, want one", len(got.TemporaryPassword))
	}
	inB := f.rawLogin(t, w.person.email, w.person.password)
	if tenant := f.capabilitiesTenant(t, inB.AccessToken); tenant != w.b.TenantID || inB.MustChangePassword {
		t.Fatalf("B's password after A's activation: signed in to %s (must change %v), want B %s", tenant, inB.MustChangePassword, w.b.TenantID)
	}
	inA := f.rawLogin(t, w.person.email, got.TemporaryPassword)
	if tenant := f.capabilitiesTenant(t, inA.AccessToken); tenant != w.a.TenantID || !inA.MustChangePassword {
		t.Fatalf("A's temporary password: signed in to %s (must change %v), want A %s and a forced change", tenant, inA.MustChangePassword, w.a.TenantID)
	}
}

// Task 4 (ADR 0079, as amended 2026-12-09): switching off a member whose person is Active in
// another company leaves the other company's login, even a temporary one: its password signs
// straight in to that company, still to be changed.
func TestE2E_SwitchOff_KeepsTheLoginOfAPersonActiveElsewhere(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w, _ := f.joinedTwo(t) // A's password is temporary: must change at first sign-in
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
// pending email-change request (it belongs to the company it was asked in); the other company's
// login, a temporary password included, and that company's session stay.
func TestE2E_SwitchOff_CancelsTheDepartingCompanysRequestOfAPersonActiveElsewhere(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inA := f.chooseCompany(t, w, w.person.membershipID)
	req := f.askEmailChange(t, inA.AccessToken, freshAddress("moving"))
	inB := f.chooseCompany(t, w, w.membershipB) // one device per login: A's session stays
	// B's login holds a temporary password again (a must-change credential with a lifetime)
	identitytest.RestoreTemporaryPassword(t, f.Pool, w.membershipB, time.Now().Add(24*time.Hour))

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
