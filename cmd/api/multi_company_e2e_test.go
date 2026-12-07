//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079: one person, one login, Active in several companies. A company adds a person Active
// elsewhere with the login they have; a signed-in person switches company with
// POST /auth/company-switches; leaving one company never touches the other's session or login.

// joinedTwo is a member of A (zeta) whom B (alpha) adds while they are Active in A: they join B
// with the login they have (person_existed), and the password B typed is not set.
func (f e2eFixture) joinedTwo(t *testing.T) twoCompanies {
	t.Helper()
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "multi")
	typed := "Typed-By-B-2026!" + m.personID[:8]
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: typed, FirstName: "Multi", LastName: "Company"})
	f.wantStatus(t, "B adds a person Active in A", r, http.StatusCreated)
	inB := decodeInto[ports.CreateUserResponse](t, r.body)
	if !inB.PersonExisted || inB.PersonID != m.personID {
		t.Fatalf("B's member: person %s person_existed %v, want A's person %s and true", inB.PersonID, inB.PersonExisted, m.personID)
	}
	f.wantSignInRefused(t, "the password B typed", m.email, typed)
	return twoCompanies{a: a, b: b, person: m, membershipB: inB.MembershipID}
}

// switchCompany posts the switch with the access token of the session switched from.
func (f e2eFixture) switchCompany(t *testing.T, token, membershipID string) httpResp {
	t.Helper()
	return f.authedJSON(t, http.MethodPost, "/api/v1/auth/company-switches", token, ports.SwitchCompanyRequest{MembershipID: membershipID})
}

// wantFieldRefused asserts a 422 validation_failed whose errors[field] is exactly [code].
func (f e2eFixture) wantFieldRefused(t *testing.T, what string, r httpResp, field, code string) {
	t.Helper()
	var refused struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	if r.status != http.StatusUnprocessableEntity || json.Unmarshal(r.body, &refused) != nil || refused.Error != ports.ErrCodeValidationFailed ||
		len(refused.Errors[field]) != 1 || refused.Errors[field][0] != code {
		t.Fatalf("%s: %d %s, want 422 validation_failed %s %s", what, r.status, r.body, field, code)
	}
}

// The join keeps the person's login and their session in A; the one password now asks which
// company.
func TestE2E_MultiCompany_JoinSecondCompany(t *testing.T) {
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "joiner")
	identitytest.ClearMustChangePassword(t, f.Pool, m.email)
	inA := f.rawLogin(t, m.email, m.password)

	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: "Typed-By-B-2026!" + m.personID[:8], FirstName: "Joining", LastName: "Twice"})
	f.wantStatus(t, "B adds the person", r, http.StatusCreated)
	inB := decodeInto[ports.CreateUserResponse](t, r.body)
	if !inB.PersonExisted || inB.PersonID != m.personID {
		t.Fatalf("B's member: person %s person_existed %v, want %s and true", inB.PersonID, inB.PersonExisted, m.personID)
	}
	if s := f.refreshStatus(t, inA.RefreshToken); s != http.StatusOK {
		t.Fatalf("the session in A after joining B refreshes: %d, want 200", s)
	}
	f.choiceRequired(t, twoCompanies{a: a, b: b, person: m, membershipB: inB.MembershipID})
}

func TestE2E_MultiCompany_Switch(t *testing.T) {
	f := newE2EFixture(t)
	w := f.joinedTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inA := f.chooseCompany(t, w, w.person.membershipID)

	r := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", inA.AccessToken, nil)
	f.wantStatus(t, "capabilities in A", r, http.StatusOK)
	want := []ports.CompanyOptionDto{
		{MembershipID: w.membershipB, TenantID: w.b.TenantID, CompanyName: "alpha"},
		{MembershipID: w.person.membershipID, TenantID: w.a.TenantID, CompanyName: "zeta"},
	}
	if got := decodeInto[ports.CapabilitiesDto](t, r.body).Companies; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("capabilities companies %+v, want %+v", got, want)
	}

	r = f.switchCompany(t, inA.AccessToken, w.membershipB)
	f.wantStatus(t, "switch to B", r, http.StatusOK)
	inB := decodeInto[ports.LoginResponse](t, r.body)
	if got := f.capabilitiesTenant(t, inB.AccessToken); got != w.b.TenantID {
		t.Fatalf("the switched session is in %s, want B %s", got, w.b.TenantID)
	}
	// review T7 M1: the session the switch ended answers like one a sign-in elsewhere ended
	r = f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: inA.RefreshToken})
	var refused struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if r.status != http.StatusUnauthorized || json.Unmarshal(r.body, &refused) != nil || refused.Reason != ports.RefreshReasonSessionReplaced {
		t.Fatalf("A's session after the switch refreshes: %d %s, want 401 reason session_replaced", r.status, r.body)
	}
	// review T7 M6: the switched session keeps the device label it was signed in with
	r = f.authedJSON(t, http.MethodGet, "/api/v1/auth/sessions", inB.AccessToken, nil)
	f.wantStatus(t, "sessions in B", r, http.StatusOK)
	if got := decodeInto[ports.ListSessionsResponse](t, r.body).Sessions; len(got) != 1 || got[0].DeviceLabel != "e2e" || got[0].TenantID != w.b.TenantID {
		t.Fatalf("sessions after the switch %+v, want the one in B on device e2e", got)
	}
	// review T7 M5: a switch to the company the session is in changes nothing
	f.wantFieldRefused(t, "a switch to the current company", f.switchCompany(t, inB.AccessToken, w.membershipB),
		"membership_id", ports.FieldCodeAlreadyCurrent)
	// the access token of an ended session is refused before the switch runs (one device at a
	// time); the switch's own 401 stale_token covers a session ended while it waited for the lock
	f.wantForbidden(t, "a second switch from A's ended session", f.switchCompany(t, inA.AccessToken, w.membershipB),
		http.StatusUnauthorized, "session_replaced")
	f.wantFieldRefused(t, "a switch to another person's membership", f.switchCompany(t, inB.AccessToken, w.a.MembershipID),
		"membership_id", ports.FieldCodeNotYours)
	if s := f.refreshStatus(t, inB.RefreshToken); s != http.StatusOK {
		t.Fatalf("B's session after the refused switches refreshes: %d, want 200", s)
	}
}

// A temporary password reaches only the forced change: the switch waits for it.
func TestE2E_Switch_RefusedUntilThePasswordIsChanged(t *testing.T) {
	f := newE2EFixture(t)
	w := f.joinedTwo(t) // the password A issued is temporary
	inA := f.chooseCompany(t, w, w.person.membershipID)
	f.requirePasswordChangeRequired(t, "a switch with a temporary password", http.MethodPost, "/api/v1/auth/company-switches",
		inA.AccessToken, ports.SwitchCompanyRequest{MembershipID: w.membershipB})
}

// Review Focus 1: switched off in A, the person's session in B lives on and they still sign in
// to B.
func TestE2E_SwitchOff_KeepsTheOtherCompanysSession(t *testing.T) {
	f := newE2EFixture(t)
	w := f.joinedTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inB := f.chooseCompany(t, w, w.membershipB)

	f.wantStatus(t, "switch off in A", f.switchOff(t, w.a.AccessToken, w.person.membershipID), http.StatusOK)
	if refreshed, signedIn := f.afterADeparture(t, w, inB); refreshed != w.b.TenantID || signedIn != w.b.TenantID {
		t.Fatalf("after the switch-off in A: refreshed in %s, signed in to %s; want B %s for both", refreshed, signedIn, w.b.TenantID)
	}
}

func TestE2E_MarkLeft_KeepsTheOtherCompanysSession(t *testing.T) {
	f := newE2EFixture(t)
	w := f.joinedTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inB := f.chooseCompany(t, w, w.membershipB)

	f.wantStatus(t, "mark as left in A", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.person.membershipID+"/departures",
		w.a.AccessToken, ports.MarkUserLeftRequest{Reason: "moved to B"}), http.StatusOK)
	if refreshed, signedIn := f.afterADeparture(t, w, inB); refreshed != w.b.TenantID || signedIn != w.b.TenantID {
		t.Fatalf("after leaving A: refreshed in %s, signed in to %s; want B %s for both", refreshed, signedIn, w.b.TenantID)
	}
}

// afterADeparture refreshes the session in B and signs the person in with their password (one
// company left, so straight in), and answers the company of each.
func (f e2eFixture) afterADeparture(t *testing.T, w twoCompanies, inB ports.LoginResponse) (refreshed, signedIn string) {
	t.Helper()
	r := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: inB.RefreshToken})
	f.wantStatus(t, "B's session refreshes", r, http.StatusOK)
	refreshed = f.capabilitiesTenant(t, decodeInto[ports.LoginResponse](t, r.body).AccessToken)
	return refreshed, f.capabilitiesTenant(t, f.rawLogin(t, w.person.email, w.person.password).AccessToken)
}

// Pre-flight F1: the person holds a temporary password B issued and a pending email change asked
// in B. Switched off in A, they still sign in to B with it (still to be changed), and B's request
// stays pending: only the departing company's request ends.
func TestE2E_SwitchOff_KeepsTheOtherCompanysCredential(t *testing.T) {
	f := newE2EFixture(t)
	w := f.activeInTwo(t) // the login A issued (still A's while switched off there)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inB := f.chooseCompany(t, w, w.membershipB)
	req := f.askEmailChange(t, inB.AccessToken, freshAddress("staying"))
	identitytest.RestoreTemporaryPassword(t, f.Pool, w.person.personID, time.Now().Add(24*time.Hour))

	f.wantStatus(t, "switch off in A", f.switchOff(t, w.a.AccessToken, w.person.membershipID), http.StatusOK)

	login := f.rawLogin(t, w.person.email, w.person.password)
	if !login.MustChangePassword {
		t.Error("B's temporary password lost its must-change flag")
	}
	if got := f.capabilitiesTenant(t, login.AccessToken); got != w.b.TenantID {
		t.Errorf("signed in to %s, want B %s", got, w.b.TenantID)
	}
	if state, _ := f.storedRequest(t, req.ID); state != "pending" {
		t.Errorf("B's email-change request after the switch-off in A: %s, want pending", state)
	}
}

// An impersonation session acts as the company, never as a person: no switch, no companies.
func TestE2E_Switch_RefusedWhileImpersonating(t *testing.T) {
	f := newE2EFixture(t)
	w := f.joinedTwo(t)
	_, sess := f.openImpersonation(t, w.a.TenantID)
	f.requireImpersonationRefused(t, "switch company", http.MethodPost, "/api/v1/auth/company-switches", sess.AccessToken,
		ports.SwitchCompanyRequest{MembershipID: w.membershipB})

	r := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", sess.AccessToken, nil)
	f.wantStatus(t, "impersonation capabilities", r, http.StatusOK)
	var got struct {
		Companies *[]ports.CompanyOptionDto `json:"companies"`
	}
	if err := json.Unmarshal(r.body, &got); err != nil || got.Companies == nil || len(*got.Companies) != 0 {
		t.Fatalf("impersonation capabilities companies: %s (%v), want []", r.body, err)
	}
}

// The carried-in fix: a company-choice token is used once, sign-out included. Choosing, signing
// out and replaying the token opens nothing.
func TestE2E_CompanyChoice_SignOutDoesNotReviveTheToken(t *testing.T) {
	f := newE2EFixture(t)
	w := f.joinedTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	choice := f.choiceRequired(t, w)
	r := f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.person.membershipID, DeviceLabel: "e2e"})
	f.wantStatus(t, "choose A", r, http.StatusOK)
	session := decodeInto[ports.LoginResponse](t, r.body)
	f.wantStatus(t, "sign out", f.postJSON(t, "/api/v1/auth/logout", ports.LogoutRequest{RefreshToken: session.RefreshToken}), http.StatusNoContent)

	replay := f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.membershipB, DeviceLabel: "e2e"})
	if replay.status != http.StatusUnauthorized || errCodeOf(replay) != ports.ErrCodeCompanyChoiceExpired {
		t.Fatalf("the token replayed after the sign-out: %d %s, want 401 company_choice_expired", replay.status, replay.body)
	}
}

// Review C1, owner decision 2026-12-08: no company takes over the login of a person another company
// still has. P is switched off in A (the state of every imported member). B adds P: P keeps A's
// login (person_existed, the password B typed never signs in), and B may not reset it (P is still
// A's: only P or LeadKart staff). A activates P: the same login, so B never knew a password of P
// and cannot enter A as them.
func TestE2E_SwitchedOffElsewhere_NoCompanyTakesTheLoginOver(t *testing.T) {
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "takeover")
	f.wantStatus(t, "switch off in A", f.switchOff(t, a.AccessToken, m.membershipID), http.StatusOK)

	typed := "Typed-By-B-2026!" + m.personID[:8]
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: typed, FirstName: "Take", LastName: "Over"})
	f.wantStatus(t, "B adds a person switched off in A", r, http.StatusCreated)
	inB := decodeInto[ports.CreateUserResponse](t, r.body)
	if !inB.PersonExisted || inB.PersonID != m.personID {
		t.Fatalf("B's member: person %s person_existed %v, want A's person and true", inB.PersonID, inB.PersonExisted)
	}
	f.wantSignInRefused(t, "the password B typed", m.email, typed)
	f.wantForbidden(t, "B resets a person still A's",
		f.authedJSON(t, http.MethodPost, "/api/v1/users/"+inB.MembershipID+"/password-resets", b.AccessToken, nil),
		http.StatusForbidden, ports.ErrCodeNotAllowedCrossCompany)
	f.wantForbidden(t, "B changes the email of a person still A's",
		f.authedJSON(t, http.MethodPut, "/api/v1/users/"+inB.MembershipID+"/email", b.AccessToken, ports.ChangeUserEmailRequest{Email: freshAddress("taken-over")}),
		http.StatusForbidden, ports.ErrCodeNotAllowedCrossCompany)

	if got := f.activatedOne(t, a.AccessToken, m.membershipID); !got.PersonExisted || got.TemporaryPassword != "" {
		t.Fatalf("A activates P: person_existed %v, password of %d characters; want the login P has", got.PersonExisted, len(got.TemporaryPassword))
	}
	f.wantSignInRefused(t, "the password B typed, once A activated P", m.email, typed)
}

// Owner decision 2026-12-08: a LeadKart staff email is never attached by a company. A company
// adding LeadKart's own owner gets 409 staff_email and no member; so does registering a company
// they would own.
func TestE2E_StaffEmail_NeverAttachedByACompany(t *testing.T) {
	f := newE2EFixture(t)
	f.registerPlatformTenant(t)
	a := f.registerAndLogin(t, "zeta")
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", a.AccessToken,
		ports.CreateUserRequest{Email: "platform-owner@e2e.test", Password: "Typed-By-A-2026!staff", FirstName: "Lead", LastName: "Kart"})
	f.wantForbidden(t, "a company adds a staff email", r, http.StatusConflict, ports.ErrCodeStaffEmail)
	r = f.authedJSON(t, http.MethodGet, "/api/v1/users?status=all&q=platform-owner", a.AccessToken, nil)
	f.wantStatus(t, "A's members", r, http.StatusOK)
	if got := decodeInto[ports.ListUsersResponse](t, r.body).Users; len(got) != 0 {
		t.Fatalf("A's members matching the staff email: %d, want none", len(got))
	}
}
