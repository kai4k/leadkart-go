//go:build integration

// arch-test:no-timeout-needed — newHTTPChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079 amendment (the known browser), through the real chain and the real identity module: a
// browser that signed in keeps its own count of wrong passwords. A stranger who knows the address
// locks only the browsers that have never signed in; the owner's browser — the token the BFF holds in
// a cookie and sends as X-Device-Token — still signs in, and is handed a renewed token. A refresh
// answers no token. The stranger's own count is the login's, as before.
func TestHTTP_KnownBrowser_AStrangersLockLeavesTheOwnersBrowserSigningIn(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	owner := f.RegisterAndLogin(t, "knowndev")
	// The password the fixture typed was set a moment ago; a sign-in trusts a browser only for a settled one.
	identitytest.SettlePassword(t, f.Pool, owner.Email)
	signIn := func(password, token, forwarded string) hosttest.HttpResp {
		h := map[string]string{"X-Forwarded-For": forwarded}
		if token != "" {
			h[ports.DeviceTokenHeader] = token
		}
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: owner.Email, Password: password, DeviceLabel: "known"}, h)
	}
	tokenOf := func(r hosttest.HttpResp) string {
		var l ports.LoginResponse
		if err := json.Unmarshal(r.Body, &l); err != nil {
			t.Fatalf("login body: %v", err)
		}
		return l.DeviceToken
	}

	first := signIn(owner.Password, "", "198.51.100.71")
	if first.Status != http.StatusOK {
		t.Fatalf("the first sign-in = %d %s", first.Status, first.Body)
	}
	token := tokenOf(first)
	if token == "" {
		t.Fatal("a full sign-in answered no device_token")
	}

	// The stranger: ten wrong passwords from a browser with no token lock the address for new browsers.
	var last hosttest.HttpResp
	for range person.MaxFailedLogins {
		last = signIn("Wrong-Password-1!", "", "198.51.100.72")
	}
	if last.Status != http.StatusLocked {
		t.Fatalf("the stranger's tenth wrong password = %d, want 423", last.Status)
	}
	if s := signIn(owner.Password, "", "198.51.100.73"); s.Status != http.StatusLocked {
		t.Fatalf("a new browser with the right password under the stranger's lock = %d, want 423", s.Status)
	}

	// The owner's browser signs in, and its token is renewed (never echoed by a failed attempt).
	again := signIn(owner.Password, token, "198.51.100.74")
	if again.Status != http.StatusOK {
		t.Fatalf("the known browser under the stranger's lock = %d %s, want 200", again.Status, again.Body)
	}
	if renewed := tokenOf(again); renewed == "" {
		t.Fatal("a known browser's sign-in answered no renewed device_token")
	}
	if wrong := signIn("Wrong-Password-1!", token, "198.51.100.74"); strings.Contains(string(wrong.Body), "device_token") {
		t.Fatalf("a failed attempt answered a device token: %s", wrong.Body)
	}

	// A refresh answers no token.
	var pair ports.LoginResponse
	if err := json.Unmarshal(again.Body, &pair); err != nil {
		t.Fatal(err)
	}
	r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken})
	if r.Status != http.StatusOK || strings.Contains(string(r.Body), "device_token") {
		t.Fatalf("refresh = %d %s, want 200 with no device_token", r.Status, r.Body)
	}

	// Ten wrong from the known browser lock that browser; the others stay as they were.
	for range person.MaxFailedLogins {
		last = signIn("Wrong-Password-1!", token, "198.51.100.75")
	}
	if last.Status != http.StatusLocked {
		t.Fatalf("ten wrong from the known browser = %d, want 423", last.Status)
	}
	if s := signIn(owner.Password, token, "198.51.100.76"); s.Status != http.StatusLocked {
		t.Fatalf("the known browser after its own ten wrong = %d, want 423", s.Status)
	}
}

// Step-up under a stranger's lock (review I1; the finding's other half: "the lock refuses step-up by a signed-in
// person"), over HTTP: the owner's session steps up with the browser's token and is refused without it. A
// stranger's ten wrong passwords locked the login for every browser that is not trusted on it; the owner's
// browser is, because the enrolment sign-in (a full sign-in with the person's own, settled password) trusted it.
func TestHTTP_KnownBrowser_StepUpUnderAStrangersLockNeedsTheBrowsersToken(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	identitytest.SettlePassword(t, f.Pool, staff.Email)
	challenge := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	secret := f.Enrol(t, challenge).Secret
	out := f.ConfirmEnrolment(t, challenge, secret)
	if out.Session == nil || out.Session.DeviceToken == "" {
		t.Fatalf("the enrolment sign-in answered no session with a device_token: %+v", out)
	}
	token := out.Session.DeviceToken

	var last hosttest.HttpResp
	for range person.MaxFailedLogins {
		last = f.LoginRaw(t, staff.Email, "Wrong-Password-1!")
	}
	if last.Status != http.StatusLocked {
		t.Fatalf("the stranger's tenth wrong password = %d, want 423", last.Status)
	}

	stepUp := func(headers map[string]string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/step-up", out.Session.AccessToken,
			ports.MfaCodeOnlyRequest{Code: hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))}, headers)
	}
	if r := stepUp(nil); r.Status != http.StatusLocked {
		t.Fatalf("step-up without the browser's token under the stranger's lock = %d %s, want 423", r.Status, r.Body)
	}
	r := stepUp(map[string]string{ports.DeviceTokenHeader: token})
	if r.Status != http.StatusOK {
		t.Fatalf("step-up with the browser's token under the stranger's lock = %d %s, want 200", r.Status, r.Body)
	}
	if got := hosttest.DecodeInto[ports.StepUpResponse](t, r.Body); got.AccessToken == "" {
		t.Fatalf("step-up answered no access token: %+v", got)
	}
}
