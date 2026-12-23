//go:build integration

// arch-test:no-timeout-needed — newHTTPChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// The second step over HTTP (review F7 I1, fix wave 1): a challenge the password step bound to a known
// browser answers 401 mfa_challenge_expired without that browser's X-Device-Token, and opens the session
// with it, renewing the same browser's token.
func TestHTTP_KnownBrowser_TheSecondStepReadsTheHeader(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	staff := f.RegisterStaff(t, false)
	identitytest.SettlePassword(t, f.Pool, staff.Email)
	secret := hosttest.SeedFactor(t, w, staff.PersonID)
	addr, err := email.New(staff.Email)
	if err != nil {
		t.Fatal(err)
	}
	deviceOf := func(token string) [16]byte {
		t.Helper()
		id, ok := w.Issuer.VerifyDeviceToken(addr, token)
		if !ok {
			t.Fatalf("the answered device_token does not verify")
		}
		return id
	}

	// A first full sign-in through the second step answers the browser's token.
	first := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{
		MfaToken: f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired), Code: hosttest.TotpAt(t, secret, time.Now()),
	})
	f.WantStatus(t, "the first second step", first, http.StatusOK)
	token := hosttest.DecodeInto[ports.LoginResponse](t, first.Body).DeviceToken
	if token == "" {
		t.Fatal("the second step's session answered no device_token")
	}

	// The known browser's password step binds the challenge to it.
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: staff.Email, Password: staff.Password, DeviceLabel: "http"}, map[string]string{ports.DeviceTokenHeader: token})
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaRequired {
		t.Fatalf("the known browser's password step = %d %s, want 403 mfa_required", r.Status, r.Body)
	}
	bound := hosttest.DecodeInto[ports.MfaChallengeProblem](t, r.Body).MfaToken
	code := hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))

	if r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: bound, Code: code}); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("the bound challenge's second step without the header = %d %s, want 401 mfa_challenge_expired", r.Status, r.Body)
	}
	r = f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login/mfa", "",
		ports.MfaCodeRequest{MfaToken: bound, Code: code}, map[string]string{ports.DeviceTokenHeader: token})
	f.WantStatus(t, "the bound challenge's second step with the header", r, http.StatusOK)
	renewed := hosttest.DecodeInto[ports.LoginResponse](t, r.Body).DeviceToken
	if renewed == "" || deviceOf(renewed) != deviceOf(token) {
		t.Fatal("the second step with the header did not renew the same browser's token")
	}
}

// The company choice over HTTP: with the browser's X-Device-Token the session renews that browser's token
// (the same device id); without it, a new browser's.
func TestHTTP_KnownBrowser_TheCompanyChoiceReadsTheHeader(t *testing.T) {
	t.Parallel()
	f, w := hosttest.NewHTTPChainFixture(t, nil)
	two := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, two.Person.Email)
	identitytest.SettlePassword(t, f.Pool, two.Person.Email)
	addr, err := email.New(two.Person.Email)
	if err != nil {
		t.Fatal(err)
	}
	choose := func(headers map[string]string) string {
		t.Helper()
		choice := f.ChoiceRequired(t, two)
		r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login/company", "",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: two.Person.MembershipID}, headers)
		f.WantStatus(t, "choose a company", r, http.StatusOK)
		token := hosttest.DecodeInto[ports.LoginResponse](t, r.Body).DeviceToken
		if token == "" {
			t.Fatal("the company choice's session answered no device_token")
		}
		return token
	}
	idOf := func(token string) [16]byte {
		t.Helper()
		id, ok := w.Issuer.VerifyDeviceToken(addr, token)
		if !ok {
			t.Fatal("the answered device_token does not verify")
		}
		return id
	}
	first := choose(nil)
	if again := choose(map[string]string{ports.DeviceTokenHeader: first}); idOf(again) != idOf(first) {
		t.Fatal("the choice with the browser's header answered another browser's token")
	}
	if other := choose(nil); idOf(other) == idOf(first) {
		t.Fatal("the choice without the header answered the known browser's token")
	}
}
