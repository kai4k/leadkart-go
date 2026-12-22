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

// ADR 0079 (amended 2026-12-09: a login is (company, email)): a person may be a member of several
// companies, each with its own login. A signed-in person switches company with
// POST /auth/company-switches, to a company their sign-in proved only; one company's admin
// actions and departures never touch another company's login or session.

// joinedTwo is a member of A (zeta) whom B (alpha) adds, typing another password, while they are
// Active in A: they join B with a login of B's own holding what B typed (to be changed); A's
// login is untouched. Each password proves its own company only.
func (f e2eFixture) joinedTwo(t *testing.T) (twoCompanies, string) {
	t.Helper()
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "multi")
	typed := "Typed-By-B-2026!" + m.personID[:8]
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: typed, FirstName: "Multi", LastName: "Company"})
	f.wantStatus(t, "B adds a person Active in A", r, http.StatusCreated)
	inB := decodeInto[ports.CreateUserResponse](t, r.body)
	if inB.PersonID != m.personID {
		t.Fatalf("B's member: person %s, want A's person %s", inB.PersonID, m.personID)
	}
	return twoCompanies{a: a, b: b, person: m, membershipB: inB.MembershipID}, typed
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

// The join gives the person a login in B (what B typed, to be changed) and keeps A's login and
// their session in A: A's password signs in to A alone, B's to B alone; no choice is asked.
func TestE2E_MultiCompany_JoinSecondCompany(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "zeta")
	b := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, a, "joiner")
	identitytest.ClearMustChangePassword(t, f.Pool, m.email)
	inA := f.rawLogin(t, m.email, m.password)

	typed := "Typed-By-B-2026!" + m.personID[:8]
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: typed, FirstName: "Joining", LastName: "Twice"})
	f.wantStatus(t, "B adds the person", r, http.StatusCreated)
	if inB := decodeInto[ports.CreateUserResponse](t, r.body); inB.PersonID != m.personID {
		t.Fatalf("B's member: person %s, want %s", inB.PersonID, m.personID)
	}
	if s := f.refreshStatus(t, inA.RefreshToken); s != http.StatusOK {
		t.Fatalf("the session in A after joining B refreshes: %d, want 200", s)
	}
	if got := f.rawLogin(t, m.email, m.password); got.MustChangePassword || f.capabilitiesTenant(t, got.AccessToken) != a.TenantID {
		t.Fatalf("A's password after the join: must change %v, want A's session with no change asked", got.MustChangePassword)
	}
	if got := f.rawLogin(t, m.email, typed); !got.MustChangePassword || f.capabilitiesTenant(t, got.AccessToken) != b.TenantID {
		t.Fatalf("the password B typed: must change %v, want B's session and a forced change", got.MustChangePassword)
	}
}

func TestE2E_MultiCompany_Switch(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t) // one password proves both companies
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
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t) // both passwords are temporary
	inA := f.chooseCompany(t, w, w.person.membershipID)
	f.requirePasswordChangeRequired(t, "a switch with a temporary password", http.MethodPost, "/api/v1/auth/company-switches",
		inA.AccessToken, ports.SwitchCompanyRequest{MembershipID: w.membershipB})
}

// Review Focus 1: switched off in A, the person's session in B lives on and they still sign in
// to B.
func TestE2E_SwitchOff_KeepsTheOtherCompanysSession(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inB := f.chooseCompany(t, w, w.membershipB)

	f.wantStatus(t, "switch off in A", f.switchOff(t, w.a.AccessToken, w.person.membershipID), http.StatusOK)
	if refreshed, signedIn := f.afterADeparture(t, w, inB); refreshed != w.b.TenantID || signedIn != w.b.TenantID {
		t.Fatalf("after the switch-off in A: refreshed in %s, signed in to %s; want B %s for both", refreshed, signedIn, w.b.TenantID)
	}
}

func TestE2E_MarkLeft_KeepsTheOtherCompanysSession(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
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
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inB := f.chooseCompany(t, w, w.membershipB)
	req := f.askEmailChange(t, inB.AccessToken, freshAddress("staying"))
	identitytest.RestoreTemporaryPassword(t, f.Pool, w.membershipB, time.Now().Add(24*time.Hour))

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
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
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
	t.Parallel()
	f := newE2EFixture(t)
	w := f.activeInTwo(t)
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

// Review C1, closed by ADR 0079's 2026-12-09 amendment (the takeover chain): P is switched off in A
// (the state of every imported member). B adds P and types a password: it is B's login, so it signs
// in to B only. B resets P's login in B and changes P's email in B, which is B's to do and touches
// A's login not at all. A activates P: A's login gets a temporary password of A's; the password B
// typed never signs in to A, a sign-in with it proves B alone, and a switch to A is refused.
func TestE2E_SwitchedOffElsewhere_NoCompanyTakesTheLoginOver(t *testing.T) {
	t.Parallel()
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
	if inB.PersonID != m.personID {
		t.Fatalf("B's member: person %s, want A's person", inB.PersonID)
	}
	reset := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+inB.MembershipID+"/password-resets", b.AccessToken, nil)
	f.wantStatus(t, "B resets its own login of P", reset, http.StatusCreated)
	bTemp := decodeInto[ports.TemporaryPasswordResponse](t, reset.body).TemporaryPassword

	got := f.activatedOne(t, a.AccessToken, m.membershipID)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("A activates P: password of %d characters, want A's own temporary password", len(got.TemporaryPassword))
	}
	f.wantSignInRefused(t, "the password B typed (B reset it)", m.email, typed)
	inBSession := f.rawLogin(t, m.email, bTemp)
	if tenant := f.capabilitiesTenant(t, inBSession.AccessToken); tenant != b.TenantID {
		t.Fatalf("B's temporary password signed in to %s, want B %s alone", tenant, b.TenantID)
	}
	identitytest.ClearMustChangePassword(t, f.Pool, m.email)
	inBSession = f.rawLogin(t, m.email, bTemp)
	f.wantFieldRefused(t, "a switch to A from a session that proved B alone", f.switchCompany(t, inBSession.AccessToken, m.membershipID),
		"membership_id", ports.FieldCodeNotYours)
	r = f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", inBSession.AccessToken, nil)
	f.wantStatus(t, "capabilities in B", r, http.StatusOK)
	if companies := decodeInto[ports.CapabilitiesDto](t, r.body).Companies; len(companies) != 1 || companies[0].MembershipID != inB.MembershipID {
		t.Fatalf("companies a session that proved B offers: %+v, want B alone", companies)
	}
	if signedIn := f.rawLogin(t, m.email, got.TemporaryPassword); f.capabilitiesTenant(t, signedIn.AccessToken) != a.TenantID {
		t.Fatal("A's temporary password did not sign in to A")
	}
}

// ADR 0079 amendment goal 4: X's admin resets P's password, changes P's email and switches P off,
// while P is also a member of Y. Each touches X's membership and login only: P's login in Y still
// signs in, under the old address, and P's session in Y lives on.
func TestE2E_MultiCompany_OneCompanysAdminActionsLeaveTheOther(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w, typed := f.joinedTwo(t) // X is A (zeta), Y is B (alpha)
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)
	inY := f.rawLogin(t, w.person.email, typed)

	reset := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.person.membershipID+"/password-resets", w.a.AccessToken, nil)
	f.wantStatus(t, "X resets P", reset, http.StatusCreated)
	f.wantStatus(t, "X changes P's email", f.authedJSON(t, http.MethodPut, "/api/v1/users/"+w.person.membershipID+"/email", w.a.AccessToken,
		ports.ChangeUserEmailRequest{Email: freshAddress("moved-in-x")}), http.StatusOK)
	f.wantStatus(t, "X switches P off", f.switchOff(t, w.a.AccessToken, w.person.membershipID), http.StatusOK)

	if s := f.refreshStatus(t, inY.RefreshToken); s != http.StatusOK {
		t.Fatalf("P's session in Y after X's actions refreshes: %d, want 200", s)
	}
	got := f.rawLogin(t, w.person.email, typed)
	if tenant := f.capabilitiesTenant(t, got.AccessToken); tenant != w.b.TenantID || got.MustChangePassword {
		t.Fatalf("P's login in Y after X's actions: signed in to %s (must change %v), want Y %s, no change asked", tenant, got.MustChangePassword, w.b.TenantID)
	}
}

// Owner decision 2026-12-08: a LeadKart staff email is never attached by a company. A company
// adding LeadKart's own owner gets 409 staff_email and no member; so does registering a company
// they would own.
func TestE2E_StaffEmail_NeverAttachedByACompany(t *testing.T) {
	t.Parallel()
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
