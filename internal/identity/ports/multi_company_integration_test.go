//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079 (amended 2026-12-09: a login is (company, email)): a person may be a member of several
// companies, each with its own login. A signed-in person switches company with
// POST /auth/company-switches, to a company their sign-in proved only; one company's admin
// actions and departures never touch another company's login or session.

// The join gives the person a login in B (what B typed, to be changed) and keeps A's login and
// their session in A: A's password signs in to A alone, B's to B alone; no choice is asked.
func TestHTTP_MultiCompany_JoinSecondCompany(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "zeta")
	b := f.RegisterAndLogin(t, "alpha")
	m := f.CreateMember(t, a, "joiner")
	identitytest.ClearMustChangePassword(t, f.Pool, m.Email)
	inA := f.RawLogin(t, m.Email, m.Password)

	typed := "Typed-By-B-2026!" + m.PersonID[:8]
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.Email, Password: typed, FirstName: "Joining", LastName: "Twice"})
	f.WantStatus(t, "B adds the person", r, http.StatusCreated)
	if inB := hosttest.DecodeInto[ports.CreateUserResponse](t, r.Body); inB.PersonID != m.PersonID {
		t.Fatalf("B's member: person %s, want %s", inB.PersonID, m.PersonID)
	}
	if s := f.RefreshStatus(t, inA.RefreshToken); s != http.StatusOK {
		t.Fatalf("the session in A after joining B refreshes: %d, want 200", s)
	}
	if got := f.RawLogin(t, m.Email, m.Password); got.MustChangePassword || f.CapabilitiesTenant(t, got.AccessToken) != a.TenantID {
		t.Fatalf("A's password after the join: must change %v, want A's session with no change asked", got.MustChangePassword)
	}
	if got := f.RawLogin(t, m.Email, typed); !got.MustChangePassword || f.CapabilitiesTenant(t, got.AccessToken) != b.TenantID {
		t.Fatalf("the password B typed: must change %v, want B's session and a forced change", got.MustChangePassword)
	}
}

func TestHTTP_MultiCompany_Switch(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t) // one password proves both companies
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	inA := f.ChooseCompany(t, w, w.Person.MembershipID)

	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", inA.AccessToken, nil)
	f.WantStatus(t, "capabilities in A", r, http.StatusOK)
	want := []ports.CompanyOptionDto{
		{MembershipID: w.MembershipB, TenantID: w.B.TenantID, CompanyName: "alpha"},
		{MembershipID: w.Person.MembershipID, TenantID: w.A.TenantID, CompanyName: "zeta"},
	}
	if got := hosttest.DecodeInto[ports.CapabilitiesDto](t, r.Body).Companies; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("capabilities companies %+v, want %+v", got, want)
	}

	r = f.SwitchCompany(t, inA.AccessToken, w.MembershipB)
	f.WantStatus(t, "switch to B", r, http.StatusOK)
	inB := hosttest.DecodeInto[ports.LoginResponse](t, r.Body)
	if got := f.CapabilitiesTenant(t, inB.AccessToken); got != w.B.TenantID {
		t.Fatalf("the switched session is in %s, want B %s", got, w.B.TenantID)
	}
	// review T7 M1: the session the switch ended answers like one a sign-in elsewhere ended
	r = f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: inA.RefreshToken})
	var refused struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if r.Status != http.StatusUnauthorized || json.Unmarshal(r.Body, &refused) != nil || refused.Reason != ports.RefreshReasonSessionReplaced {
		t.Fatalf("A's session after the switch refreshes: %d %s, want 401 reason session_replaced", r.Status, r.Body)
	}
	// review T7 M6: the switched session keeps the device label it was signed in with
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", inB.AccessToken, nil)
	f.WantStatus(t, "sessions in B", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.ListSessionsResponse](t, r.Body).Sessions; len(got) != 1 || got[0].DeviceLabel != "http" || got[0].TenantID != w.B.TenantID {
		t.Fatalf("sessions after the switch %+v, want the one in B on device http", got)
	}
	// review T7 M5: a switch to the company the session is in changes nothing
	f.WantFieldRefused(t, "a switch to the current company", f.SwitchCompany(t, inB.AccessToken, w.MembershipB),
		"membership_id", ports.FieldCodeAlreadyCurrent)
	// the access token of an ended session is refused before the switch runs (one device at a
	// time); the switch's own 401 stale_token covers a session ended while it waited for the lock
	f.WantForbidden(t, "a second switch from A's ended session", f.SwitchCompany(t, inA.AccessToken, w.MembershipB),
		http.StatusUnauthorized, "session_replaced")
	f.WantFieldRefused(t, "a switch to another person's membership", f.SwitchCompany(t, inB.AccessToken, w.A.MembershipID),
		"membership_id", ports.FieldCodeNotYours)
	if s := f.RefreshStatus(t, inB.RefreshToken); s != http.StatusOK {
		t.Fatalf("B's session after the refused switches refreshes: %d, want 200", s)
	}
}

// A temporary password reaches only the forced change: the switch waits for it.
func TestHTTP_Switch_RefusedUntilThePasswordIsChanged(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t) // both passwords are temporary
	inA := f.ChooseCompany(t, w, w.Person.MembershipID)
	f.RequirePasswordChangeRequired(t, "a switch with a temporary password", http.MethodPost, "/api/v1/auth/company-switches",
		inA.AccessToken, ports.SwitchCompanyRequest{MembershipID: w.MembershipB})
}

// Review Focus 1: switched off in A, the person's session in B lives on and they still sign in
// to B.
func TestHTTP_SwitchOff_KeepsTheOtherCompanysSession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	inB := f.ChooseCompany(t, w, w.MembershipB)

	f.WantStatus(t, "switch off in A", f.SwitchOff(t, w.A.AccessToken, w.Person.MembershipID), http.StatusOK)
	if refreshed, signedIn := f.AfterADeparture(t, w, inB); refreshed != w.B.TenantID || signedIn != w.B.TenantID {
		t.Fatalf("after the switch-off in A: refreshed in %s, signed in to %s; want B %s for both", refreshed, signedIn, w.B.TenantID)
	}
}

func TestHTTP_MarkLeft_KeepsTheOtherCompanysSession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	inB := f.ChooseCompany(t, w, w.MembershipB)

	f.WantStatus(t, "mark as left in A", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Person.MembershipID+"/departures",
		w.A.AccessToken, ports.MarkUserLeftRequest{Reason: "moved to B"}), http.StatusOK)
	if refreshed, signedIn := f.AfterADeparture(t, w, inB); refreshed != w.B.TenantID || signedIn != w.B.TenantID {
		t.Fatalf("after leaving A: refreshed in %s, signed in to %s; want B %s for both", refreshed, signedIn, w.B.TenantID)
	}
}

// Pre-flight F1: the person holds a temporary password B issued and a pending email change asked
// in B. Switched off in A, they still sign in to B with it (still to be changed), and B's request
// stays pending: only the departing company's request ends.
func TestHTTP_SwitchOff_KeepsTheOtherCompanysCredential(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	inB := f.ChooseCompany(t, w, w.MembershipB)
	req := f.AskEmailChange(t, inB.AccessToken, hosttest.FreshAddress("staying"))
	identitytest.RestoreTemporaryPassword(t, f.Pool, w.MembershipB, time.Now().Add(24*time.Hour))

	f.WantStatus(t, "switch off in A", f.SwitchOff(t, w.A.AccessToken, w.Person.MembershipID), http.StatusOK)

	login := f.RawLogin(t, w.Person.Email, w.Person.Password)
	if !login.MustChangePassword {
		t.Error("B's temporary password lost its must-change flag")
	}
	if got := f.CapabilitiesTenant(t, login.AccessToken); got != w.B.TenantID {
		t.Errorf("signed in to %s, want B %s", got, w.B.TenantID)
	}
	if state, _ := f.StoredRequest(t, req.ID); state != "pending" {
		t.Errorf("B's email-change request after the switch-off in A: %s, want pending", state)
	}
}

// An impersonation session acts as the company, never as a person: no switch, no companies.
func TestHTTP_Switch_RefusedWhileImpersonating(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	_, sess := f.OpenImpersonation(t, w.A.TenantID)
	f.RequireImpersonationRefused(t, "switch company", http.MethodPost, "/api/v1/auth/company-switches", sess.AccessToken,
		ports.SwitchCompanyRequest{MembershipID: w.MembershipB})

	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", sess.AccessToken, nil)
	f.WantStatus(t, "impersonation capabilities", r, http.StatusOK)
	var got struct {
		Companies *[]ports.CompanyOptionDto `json:"companies"`
	}
	if err := json.Unmarshal(r.Body, &got); err != nil || got.Companies == nil || len(*got.Companies) != 0 {
		t.Fatalf("impersonation capabilities companies: %s (%v), want []", r.Body, err)
	}
}

// The carried-in fix: a company-choice token is used once, sign-out included. Choosing, signing
// out and replaying the token opens nothing.
func TestHTTP_CompanyChoice_SignOutDoesNotReviveTheToken(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	choice := f.ChoiceRequired(t, w)
	r := f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.Person.MembershipID, DeviceLabel: "http"})
	f.WantStatus(t, "choose A", r, http.StatusOK)
	session := hosttest.DecodeInto[ports.LoginResponse](t, r.Body)
	f.WantStatus(t, "sign out", f.PostJSON(t, "/api/v1/auth/logout", ports.LogoutRequest{RefreshToken: session.RefreshToken}), http.StatusNoContent)

	replay := f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.MembershipB, DeviceLabel: "http"})
	if replay.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(replay) != ports.ErrCodeCompanyChoiceExpired {
		t.Fatalf("the token replayed after the sign-out: %d %s, want 401 company_choice_expired", replay.Status, replay.Body)
	}
}

// Review C1, closed by ADR 0079's 2026-12-09 amendment (the takeover chain): P is switched off in A
// (the state of every imported member). B adds P and types a password: it is B's login, so it signs
// in to B only. B resets P's login in B and changes P's email in B, which is B's to do and touches
// A's login not at all. A activates P: A's login gets a temporary password of A's; the password B
// typed never signs in to A, a sign-in with it proves B alone, and a switch to A is refused.
func TestHTTP_SwitchedOffElsewhere_NoCompanyTakesTheLoginOver(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "zeta")
	b := f.RegisterAndLogin(t, "alpha")
	m := f.CreateMember(t, a, "takeover")
	f.WantStatus(t, "switch off in A", f.SwitchOff(t, a.AccessToken, m.MembershipID), http.StatusOK)

	typed := "Typed-By-B-2026!" + m.PersonID[:8]
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.Email, Password: typed, FirstName: "Take", LastName: "Over"})
	f.WantStatus(t, "B adds a person switched off in A", r, http.StatusCreated)
	inB := hosttest.DecodeInto[ports.CreateUserResponse](t, r.Body)
	if inB.PersonID != m.PersonID {
		t.Fatalf("B's member: person %s, want A's person", inB.PersonID)
	}
	reset := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+inB.MembershipID+"/password-resets", b.AccessToken, nil)
	f.WantStatus(t, "B resets its own login of P", reset, http.StatusCreated)
	bTemp := hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, reset.Body).TemporaryPassword

	got := f.ActivatedOne(t, a.AccessToken, m.MembershipID)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("A activates P: password of %d characters, want A's own temporary password", len(got.TemporaryPassword))
	}
	f.WantSignInRefused(t, "the password B typed (B reset it)", m.Email, typed)
	inBSession := f.RawLogin(t, m.Email, bTemp)
	if tenant := f.CapabilitiesTenant(t, inBSession.AccessToken); tenant != b.TenantID {
		t.Fatalf("B's temporary password signed in to %s, want B %s alone", tenant, b.TenantID)
	}
	identitytest.ClearMustChangePassword(t, f.Pool, m.Email)
	inBSession = f.RawLogin(t, m.Email, bTemp)
	f.WantFieldRefused(t, "a switch to A from a session that proved B alone", f.SwitchCompany(t, inBSession.AccessToken, m.MembershipID),
		"membership_id", ports.FieldCodeNotYours)
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", inBSession.AccessToken, nil)
	f.WantStatus(t, "capabilities in B", r, http.StatusOK)
	if companies := hosttest.DecodeInto[ports.CapabilitiesDto](t, r.Body).Companies; len(companies) != 1 || companies[0].MembershipID != inB.MembershipID {
		t.Fatalf("companies a session that proved B offers: %+v, want B alone", companies)
	}
	if signedIn := f.RawLogin(t, m.Email, got.TemporaryPassword); f.CapabilitiesTenant(t, signedIn.AccessToken) != a.TenantID {
		t.Fatal("A's temporary password did not sign in to A")
	}
}

// ADR 0079 amendment goal 4: X's admin resets P's password, changes P's email and switches P off,
// while P is also a member of Y. Each touches X's membership and login only: P's login in Y still
// signs in, under the old address, and P's session in Y lives on.
func TestHTTP_MultiCompany_OneCompanysAdminActionsLeaveTheOther(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w, typed := f.JoinedTwo(t) // X is A (zeta), Y is B (alpha)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	inY := f.RawLogin(t, w.Person.Email, typed)

	reset := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Person.MembershipID+"/password-resets", w.A.AccessToken, nil)
	f.WantStatus(t, "X resets P", reset, http.StatusCreated)
	f.WantStatus(t, "X changes P's email", f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+w.Person.MembershipID+"/email", w.A.AccessToken,
		ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("moved-in-x")}), http.StatusOK)
	f.WantStatus(t, "X switches P off", f.SwitchOff(t, w.A.AccessToken, w.Person.MembershipID), http.StatusOK)

	if s := f.RefreshStatus(t, inY.RefreshToken); s != http.StatusOK {
		t.Fatalf("P's session in Y after X's actions refreshes: %d, want 200", s)
	}
	got := f.RawLogin(t, w.Person.Email, typed)
	if tenant := f.CapabilitiesTenant(t, got.AccessToken); tenant != w.B.TenantID || got.MustChangePassword {
		t.Fatalf("P's login in Y after X's actions: signed in to %s (must change %v), want Y %s, no change asked", tenant, got.MustChangePassword, w.B.TenantID)
	}
}

// Owner decision 2026-12-08: a LeadKart staff email is never attached by a company. A company
// adding LeadKart's own owner gets 409 staff_email and no member; so does registering a company
// they would own.
func TestHTTP_StaffEmail_NeverAttachedByACompany(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	f.RegisterPlatformTenant(t)
	a := f.RegisterAndLogin(t, "zeta")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", a.AccessToken,
		ports.CreateUserRequest{Email: "platform-owner@http.test", Password: "Typed-By-A-2026!staff", FirstName: "Lead", LastName: "Kart"})
	f.WantForbidden(t, "a company adds a staff email", r, http.StatusConflict, ports.ErrCodeStaffEmail)
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/users?status=all&q=platform-owner", a.AccessToken, nil)
	f.WantStatus(t, "A's members", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.ListUsersResponse](t, r.Body).Users; len(got) != 0 {
		t.Fatalf("A's members matching the staff email: %d, want none", len(got))
	}
}
