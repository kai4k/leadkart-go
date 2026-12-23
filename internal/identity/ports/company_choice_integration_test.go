//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(), the two racers' too (they are
// joined before the test returns).
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock (the expiry test
// moves a wall clock forward); no time-dependent logic of the test's own.

package ports_test

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079 (amended 2026-12-09: a login is (company, email)): a right password that proves more
// than one open company answers 403 company_choice_required with a short-lived token;
// POST /auth/login/companies lists what it offers and POST /auth/login/company exchanges it for a
// session in the company chosen.

func TestHTTP_CompanyChoice_FullFlow(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	choice := f.ChoiceRequired(t, w)

	r := f.PostJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: choice.CompanyChoiceToken})
	f.WantStatus(t, "list the companies", r, http.StatusOK)
	list := hosttest.DecodeInto[ports.CompanyChoiceListResponse](t, r.Body)
	if len(list.Companies) != 2 || list.Companies[0] != choice.Companies[0] || list.Companies[1] != choice.Companies[1] || !list.ExpiresAt.Equal(choice.ExpiresAt) {
		t.Fatalf("list %+v, want the login's %+v until %v", list, choice.Companies, choice.ExpiresAt)
	}

	// a membership the token did not offer: 422 errors.membership_id ["not_offered"]
	r = f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: ids.NewV7().String()})
	f.WantFieldRefused(t, "a membership not offered", r, "membership_id", ports.FieldCodeNotOffered)

	r = f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.Person.MembershipID, DeviceLabel: "http"})
	f.WantStatus(t, "choose A", r, http.StatusOK)
	session := hosttest.DecodeInto[ports.LoginResponse](t, r.Body)
	// review T4-6 M1: the token is used once; M2: the listing refuses it too
	for what, again := range map[string]hosttest.HttpResp{
		"choose again": f.PostJSON(t, "/api/v1/auth/login/company",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.MembershipB, DeviceLabel: "http"}),
		"list again": f.PostJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: choice.CompanyChoiceToken}),
	} {
		if again.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(again) != ports.ErrCodeCompanyChoiceExpired {
			t.Errorf("%s with the used token: %d %s, want 401 company_choice_expired", what, again.Status, again.Body)
		}
	}
	if got := f.CapabilitiesTenant(t, session.AccessToken); got != w.A.TenantID {
		t.Fatalf("the chosen session is in %s, want A %s", got, w.A.TenantID)
	}
	// the session stays in the company it was opened in
	r = f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: session.RefreshToken})
	f.WantStatus(t, "refresh", r, http.StatusOK)
	if got := f.CapabilitiesTenant(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body).AccessToken); got != w.A.TenantID {
		t.Fatalf("the refreshed session is in %s, want A %s", got, w.A.TenantID)
	}
}

// Review T4-6 M1: two choices with one token at the same instant open one session; the other is
// refused as expired (the person row orders them, never a deadlock or a 500).
func TestHTTP_CompanyChoice_ConcurrentReplayOpensOneSession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	choice := f.ChoiceRequired(t, w)

	res := make([]hosttest.HttpResp, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, id := range []string{w.Person.MembershipID, w.MembershipB} {
		wg.Go(func() {
			<-start
			res[i], errs[i] = f.TryDo(t.Context(), http.MethodPost, "/api/v1/auth/login/company", "",
				ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: id, DeviceLabel: "http"}, nil)
		})
	}
	close(start)
	wg.Wait()
	won := 0
	for i, r := range res {
		switch {
		case errs[i] != nil:
			t.Fatalf("racer %d: %v", i, errs[i])
		case r.Status == http.StatusOK:
			won++
		case r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeCompanyChoiceExpired:
			t.Errorf("racer %d: %d %s, want 200 or 401 company_choice_expired", i, r.Status, r.Body)
		}
	}
	if won != 1 {
		t.Fatalf("%d choices opened a session, want exactly one", won)
	}
}

// Review T4-6 M2: the listing checks the token like the choice does. A password change since the
// token was issued lists nothing: 401 company_choice_expired, the choice's own answer.
func TestHTTP_CompanyChoice_PasswordChangeExpiresTheListing(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	session := f.ChooseCompany(t, w, w.Person.MembershipID)
	stale := f.ChoiceRequired(t, w) // issued under the session just opened, then the password changes
	f.WantStatus(t, "change the password", f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", session.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: w.Person.Password, NewPassword: "Another-Pass-2026!" + w.Person.PersonID[:8]}), http.StatusNoContent)

	for what, r := range map[string]hosttest.HttpResp{
		"list": f.PostJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: stale.CompanyChoiceToken}),
		"choose": f.PostJSON(t, "/api/v1/auth/login/company",
			ports.CompanyChoiceRequest{CompanyChoiceToken: stale.CompanyChoiceToken, MembershipID: w.Person.MembershipID}),
	} {
		if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeCompanyChoiceExpired {
			t.Errorf("%s after a password change: %d %s, want 401 company_choice_expired", what, r.Status, r.Body)
		}
	}
}

func TestHTTP_CompanyChoice_ExpiredToken(t *testing.T) {
	t.Parallel()
	clock := &hosttest.WallClock{}
	f := hosttest.NewHTTPFixtureAt(t, clock.Now)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	choice := f.ChoiceRequired(t, w)

	clock.Advance(6 * time.Minute)
	for what, r := range map[string]hosttest.HttpResp{
		"list": f.PostJSON(t, "/api/v1/auth/login/companies", ports.CompanyChoiceListRequest{CompanyChoiceToken: choice.CompanyChoiceToken}),
		"choose": f.PostJSON(t, "/api/v1/auth/login/company",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: w.Person.MembershipID}),
	} {
		if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeCompanyChoiceExpired {
			t.Errorf("%s six minutes on: %d %s, want 401 company_choice_expired", what, r.Status, r.Body)
		}
	}
}

// ADR 0079 amendment (2026-12-09; F7 superseded): activating a member whose person is Active in
// another company issues this company's login a temporary password, as for anyone. The other
// company's login is untouched: its password now proves that company alone, and the temporary
// password proves A alone.
func TestHTTP_Activations_ActiveElsewhereIssuesThisCompanysLogin(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	f.WantStatus(t, "switch off in A", f.SwitchOff(t, w.A.AccessToken, w.Person.MembershipID), http.StatusOK)
	got := f.ActivatedOne(t, w.A.AccessToken, w.Person.MembershipID)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("activation in A of a person Active in B: temporary password of %d characters, want one", len(got.TemporaryPassword))
	}
	inB := f.RawLogin(t, w.Person.Email, w.Person.Password)
	if tenant := f.CapabilitiesTenant(t, inB.AccessToken); tenant != w.B.TenantID || inB.MustChangePassword {
		t.Fatalf("B's password after A's activation: signed in to %s (must change %v), want B %s", tenant, inB.MustChangePassword, w.B.TenantID)
	}
	inA := f.RawLogin(t, w.Person.Email, got.TemporaryPassword)
	if tenant := f.CapabilitiesTenant(t, inA.AccessToken); tenant != w.A.TenantID || !inA.MustChangePassword {
		t.Fatalf("A's temporary password: signed in to %s (must change %v), want A %s and a forced change", tenant, inA.MustChangePassword, w.A.TenantID)
	}
}

// Task 4 (ADR 0079, as amended 2026-12-09): switching off a member whose person is Active in
// another company leaves the other company's login, even a temporary one: its password signs
// straight in to that company, still to be changed.
func TestHTTP_SwitchOff_KeepsTheLoginOfAPersonActiveElsewhere(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w, _ := f.JoinedTwo(t) // A's password is temporary: must change at first sign-in
	f.WantStatus(t, "switch off in B", f.SwitchOff(t, w.B.AccessToken, w.MembershipB), http.StatusOK)

	login := f.RawLogin(t, w.Person.Email, w.Person.Password)
	if !login.MustChangePassword {
		t.Fatal("the temporary password lost its must-change flag")
	}
	if got := f.CapabilitiesTenant(t, login.AccessToken); got != w.A.TenantID {
		t.Fatalf("signed in to %s, want A %s (the only company left)", got, w.A.TenantID)
	}
}

// Fix round 1, I1 (ADR 0079 F1 as amended): a departure always cancels the departing company's
// pending email-change request (it belongs to the company it was asked in); the other company's
// login, a temporary password included, and that company's session stay.
func TestHTTP_SwitchOff_CancelsTheDepartingCompanysRequestOfAPersonActiveElsewhere(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)
	inA := f.ChooseCompany(t, w, w.Person.MembershipID)
	req := f.AskEmailChange(t, inA.AccessToken, hosttest.FreshAddress("moving"))
	inB := f.ChooseCompany(t, w, w.MembershipB) // one device per login: A's session stays
	// B's login holds a temporary password again (a must-change credential with a lifetime)
	identitytest.RestoreTemporaryPassword(t, f.Pool, w.MembershipB, time.Now().Add(24*time.Hour))

	f.WantStatus(t, "switch off in A", f.SwitchOff(t, w.A.AccessToken, w.Person.MembershipID), http.StatusOK)

	if state, cause := f.StoredRequest(t, req.ID); state != "cancelled" || cause != "requester_left" {
		t.Errorf("A's request after the switch-off: %s %s, want cancelled requester_left", state, cause)
	}
	r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: inB.RefreshToken})
	f.WantStatus(t, "B's session refreshes", r, http.StatusOK)
	if got := f.CapabilitiesTenant(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body).AccessToken); got != w.B.TenantID {
		t.Errorf("B's refreshed session is in %s, want B %s", got, w.B.TenantID)
	}
	if login := f.RawLogin(t, w.Person.Email, w.Person.Password); !login.MustChangePassword {
		t.Error("the temporary password lost its must-change flag")
	}
}
