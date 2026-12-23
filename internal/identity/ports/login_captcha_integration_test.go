//go:build integration

// arch-test:no-timeout-needed — newHTTPChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/altcha-org/altcha-lib-go/v2"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const (
	challengeRoute = "/api/v1/auth/login/challenges"
	captchaTestKey = "captcha-key-0123456789abcdef0123456789"
)

// solveChallenge does what the ALTCHA widget does: fetch, search for the counter, submit base64 JSON.
func solveChallenge(t *testing.T, f hosttest.HTTPFixture) string {
	t.Helper()
	res := f.DoWithHeaders(t, http.MethodGet, challengeRoute, "", nil, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("challenge = %d %s", res.Status, res.Body)
	}
	var ch altcha.Challenge
	if err := json.Unmarshal(res.Body, &ch); err != nil {
		t.Fatalf("challenge body %s: %v", res.Body, err)
	}
	solution, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: ch, DeriveKey: altcha.DeriveKeyPBKDF2()})
	if err != nil || solution == nil {
		t.Fatalf("solve: %v", err)
	}
	raw, err := json.Marshal(altcha.Payload{Challenge: ch, Solution: *solution})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func signIn(t *testing.T, f hosttest.HTTPFixture, email, password, captcha string) (int, string) {
	t.Helper()
	res := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: email, Password: password, DeviceLabel: "captcha", Captcha: captcha}, nil)
	var problem struct {
		Code string `json:"error"`
	}
	if err := json.Unmarshal(res.Body, &problem); err != nil {
		t.Fatalf("login answer %s: %v", res.Body, err)
	}
	return res.Status, problem.Code
}

// ADR 0093: in `required` mode sign-in takes a solved challenge, once, checked before anything
// about the account.
func TestHTTP_Login_RequiredCaptcha(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, func(c *config.AppConfig) {
		c.Identity.SignInCaptcha = config.CaptchaRequired
		c.Identity.CaptchaKey = captchaTestKey
	})
	reg := f.RegisterOnly(t, "captcha")
	identitytest.ClearMustChangePassword(t, f.Pool, reg.Email)

	expect := func(name, email, password, captcha string, status int, code string) {
		t.Helper()
		if s, c := signIn(t, f, email, password, captcha); s != status || c != code {
			t.Errorf("%s: %d %q, want %d %q", name, s, c, status, code)
		}
	}
	for _, email := range []string{reg.Email, "nobody@http.test"} {
		expect("missing "+email, email, reg.Password, "", http.StatusUnprocessableEntity, ports.ErrCodeCaptchaRequired)
		expect("garbage "+email, email, reg.Password, "bm90IGpzb24=", http.StatusUnprocessableEntity, ports.ErrCodeCaptchaInvalid)
	}
	solved := solveChallenge(t, f)
	expect("solved", reg.Email, reg.Password, solved, http.StatusOK, "")
	expect("replayed", reg.Email, reg.Password, solved, http.StatusUnprocessableEntity, ports.ErrCodeCaptchaInvalid)
	expect("solved, wrong password", reg.Email, "Wrong-Password-1!", solveChallenge(t, f), http.StatusUnauthorized, ports.ErrCodeInvalidCredentials)
}

// With the default `off`, sign-in is as before: no captcha is asked for, and whatever a client
// sends is not looked at. With no key there is no challenge to fetch.
func TestHTTP_Login_CaptchaOffChangesNothing(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	reg := f.RegisterAndLogin(t, "nocaptcha")
	for _, captcha := range []string{"", "rubbish"} {
		if s, c := signIn(t, f, reg.Email, reg.Password, captcha); s != http.StatusOK {
			t.Errorf("captcha %q = %d %q, want 200", captcha, s, c)
		}
	}
	if res := f.DoWithHeaders(t, http.MethodGet, challengeRoute, "", nil, nil); res.Status != http.StatusNotFound {
		t.Errorf("challenge with no key = %d %s, want 404", res.Status, res.Body)
	}
}
