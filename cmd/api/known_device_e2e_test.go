//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079 amendment (the known browser), through the real chain and the real identity module: a
// browser that signed in keeps its own count of wrong passwords. A stranger who knows the address
// locks only the browsers that have never signed in; the owner's browser — the token the BFF holds in
// a cookie and sends as X-Device-Token — still signs in, and is handed a renewed token. A refresh
// answers no token. The stranger's own count is the login's, as before.
func TestE2E_KnownBrowser_AStrangersLockLeavesTheOwnersBrowserSigningIn(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	owner := f.registerAndLogin(t, "knowndev")
	// The password the fixture typed was set a moment ago; a sign-in trusts a browser only for a settled one.
	identitytest.SettlePassword(t, f.Pool, owner.Email)
	signIn := func(password, token, forwarded string) httpResp {
		h := map[string]string{"X-Forwarded-For": forwarded}
		if token != "" {
			h[ports.DeviceTokenHeader] = token
		}
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: owner.Email, Password: password, DeviceLabel: "known"}, h)
	}
	tokenOf := func(r httpResp) string {
		var l ports.LoginResponse
		if err := json.Unmarshal(r.body, &l); err != nil {
			t.Fatalf("login body: %v", err)
		}
		return l.DeviceToken
	}

	first := signIn(owner.Password, "", "198.51.100.71")
	if first.status != http.StatusOK {
		t.Fatalf("the first sign-in = %d %s", first.status, first.body)
	}
	token := tokenOf(first)
	if token == "" {
		t.Fatal("a full sign-in answered no device_token")
	}

	// The stranger: ten wrong passwords from a browser with no token lock the address for new browsers.
	var last httpResp
	for range person.MaxFailedLogins {
		last = signIn("Wrong-Password-1!", "", "198.51.100.72")
	}
	if last.status != http.StatusLocked {
		t.Fatalf("the stranger's tenth wrong password = %d, want 423", last.status)
	}
	if s := signIn(owner.Password, "", "198.51.100.73"); s.status != http.StatusLocked {
		t.Fatalf("a new browser with the right password under the stranger's lock = %d, want 423", s.status)
	}

	// The owner's browser signs in, and its token is renewed (never echoed by a failed attempt).
	again := signIn(owner.Password, token, "198.51.100.74")
	if again.status != http.StatusOK {
		t.Fatalf("the known browser under the stranger's lock = %d %s, want 200", again.status, again.body)
	}
	if renewed := tokenOf(again); renewed == "" {
		t.Fatal("a known browser's sign-in answered no renewed device_token")
	}
	if wrong := signIn("Wrong-Password-1!", token, "198.51.100.74"); strings.Contains(string(wrong.body), "device_token") {
		t.Fatalf("a failed attempt answered a device token: %s", wrong.body)
	}

	// A refresh answers no token.
	var pair ports.LoginResponse
	if err := json.Unmarshal(again.body, &pair); err != nil {
		t.Fatal(err)
	}
	r := f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken})
	if r.status != http.StatusOK || strings.Contains(string(r.body), "device_token") {
		t.Fatalf("refresh = %d %s, want 200 with no device_token", r.status, r.body)
	}

	// Ten wrong from the known browser lock that browser; the others stay as they were.
	for range person.MaxFailedLogins {
		last = signIn("Wrong-Password-1!", token, "198.51.100.75")
	}
	if last.status != http.StatusLocked {
		t.Fatalf("ten wrong from the known browser = %d, want 423", last.status)
	}
	if s := signIn(owner.Password, token, "198.51.100.76"); s.status != http.StatusLocked {
		t.Fatalf("the known browser after its own ten wrong = %d, want 423", s.status)
	}
}

// The known browsers' digest is keyed by the lockout key the phantom counter uses, not by the JWT signing
// secret (review M2): an issuer under another signing secret and the same lockout key digests alike, and one
// under another lockout key does not.
func TestE2E_KnownBrowser_TheDigestFollowsTheLockoutKeyNotTheSigningKey(t *testing.T) {
	lockout := []byte("0123456789abcdef0123456789abcdef")
	_, wiring := newE2EChainFixture(t, func(c *config.AppConfig) {
		c.Identity.LockoutKey = base64.StdEncoding.EncodeToString(lockout)
	})
	id, err := jwt.NewDeviceID()
	if err != nil {
		t.Fatal(err)
	}
	other, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "rotated", Secret: []byte("fedcba9876543210fedcba9876543210")}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	other.UseDeviceDigestKey(lockout)
	if wiring.Issuer.DeviceDigest(id) != other.DeviceDigest(id) {
		t.Fatal("the wired digest is not keyed by the lockout key")
	}
	other.UseDeviceDigestKey([]byte("another-lockout-key-0123456789!!"))
	if wiring.Issuer.DeviceDigest(id) == other.DeviceDigest(id) {
		t.Fatal("the wired digest ignores the lockout key")
	}
}

// Step-up under a stranger's lock (review I1; the finding's other half: "the lock refuses step-up by a signed-in
// person"), over HTTP: the owner's session steps up with the browser's token and is refused without it. A
// stranger's ten wrong passwords locked the login for every browser that is not trusted on it; the owner's
// browser is, because the enrolment sign-in (a full sign-in with the person's own, settled password) trusted it.
func TestE2E_KnownBrowser_StepUpUnderAStrangersLockNeedsTheBrowsersToken(t *testing.T) {
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	identitytest.SettlePassword(t, f.Pool, staff.email)
	challenge := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	secret := f.enrol(t, challenge).Secret
	out := f.confirmEnrolment(t, challenge, secret)
	if out.Session == nil || out.Session.DeviceToken == "" {
		t.Fatalf("the enrolment sign-in answered no session with a device_token: %+v", out)
	}
	token := out.Session.DeviceToken

	var last httpResp
	for range person.MaxFailedLogins {
		last = f.loginRaw(t, staff.email, "Wrong-Password-1!")
	}
	if last.status != http.StatusLocked {
		t.Fatalf("the stranger's tenth wrong password = %d, want 423", last.status)
	}

	stepUp := func(headers map[string]string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/step-up", out.Session.AccessToken,
			ports.MfaCodeOnlyRequest{Code: totpAt(t, secret, time.Now().Add(30*time.Second))}, headers)
	}
	if r := stepUp(nil); r.status != http.StatusLocked {
		t.Fatalf("step-up without the browser's token under the stranger's lock = %d %s, want 423", r.status, r.body)
	}
	r := stepUp(map[string]string{ports.DeviceTokenHeader: token})
	if r.status != http.StatusOK {
		t.Fatalf("step-up with the browser's token under the stranger's lock = %d %s, want 200", r.status, r.body)
	}
	if got := decodeInto[ports.StepUpResponse](t, r.body); got.AccessToken == "" {
		t.Fatalf("step-up answered no access token: %+v", got)
	}
}
