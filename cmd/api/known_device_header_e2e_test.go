//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// The second step over HTTP (review F7 I1, fix wave 1): a challenge the password step bound to a known
// browser answers 401 mfa_challenge_expired without that browser's X-Device-Token, and opens the session
// with it, renewing the same browser's token.
func TestE2E_KnownBrowser_TheSecondStepReadsTheHeader(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	staff := f.registerStaff(t, false)
	identitytest.SettlePassword(t, f.Pool, staff.email)
	secret := seedFactor(t, w, staff.personID)
	addr, err := email.New(staff.email)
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
	first := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{
		MfaToken: f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired), Code: totpAt(t, secret, time.Now()),
	})
	f.wantStatus(t, "the first second step", first, http.StatusOK)
	token := decodeInto[ports.LoginResponse](t, first.body).DeviceToken
	if token == "" {
		t.Fatal("the second step's session answered no device_token")
	}

	// The known browser's password step binds the challenge to it.
	r := f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: staff.email, Password: staff.password, DeviceLabel: "e2e"}, map[string]string{ports.DeviceTokenHeader: token})
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeMfaRequired {
		t.Fatalf("the known browser's password step = %d %s, want 403 mfa_required", r.status, r.body)
	}
	bound := decodeInto[ports.MfaChallengeProblem](t, r.body).MfaToken
	code := totpAt(t, secret, time.Now().Add(30*time.Second))

	if r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: bound, Code: code}); r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("the bound challenge's second step without the header = %d %s, want 401 mfa_challenge_expired", r.status, r.body)
	}
	r = f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login/mfa", "",
		ports.MfaCodeRequest{MfaToken: bound, Code: code}, map[string]string{ports.DeviceTokenHeader: token})
	f.wantStatus(t, "the bound challenge's second step with the header", r, http.StatusOK)
	renewed := decodeInto[ports.LoginResponse](t, r.body).DeviceToken
	if renewed == "" || deviceOf(renewed) != deviceOf(token) {
		t.Fatal("the second step with the header did not renew the same browser's token")
	}
}

// The company choice over HTTP: with the browser's X-Device-Token the session renews that browser's token
// (the same device id); without it, a new browser's.
func TestE2E_KnownBrowser_TheCompanyChoiceReadsTheHeader(t *testing.T) {
	t.Parallel()
	f, w := newE2EChainFixture(t, nil)
	two := f.activeInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, two.person.email)
	identitytest.SettlePassword(t, f.Pool, two.person.email)
	addr, err := email.New(two.person.email)
	if err != nil {
		t.Fatal(err)
	}
	choose := func(headers map[string]string) string {
		t.Helper()
		choice := f.choiceRequired(t, two)
		r := f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login/company", "",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: two.person.membershipID}, headers)
		f.wantStatus(t, "choose a company", r, http.StatusOK)
		token := decodeInto[ports.LoginResponse](t, r.body).DeviceToken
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
