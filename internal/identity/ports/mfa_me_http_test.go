package ports

import (
	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The known browser's token rides in the X-Device-Token header on every route that reads it (ADR 0079
// amendment; review I1): losing it silently on step-up would bring back half of F7 ("the lock refuses
// step-up") and on a second step or a company choice would make a known browser answer no renewed token.
// One table, one request carrying the header per route; a route that drops it fails here.
func TestDeviceToken_EveryRouteThatReadsItPassesTheHeaderThrough(t *testing.T) {
	t.Parallel()
	const token = "v1.some-device-token.1766000000.sig"
	routes := []struct {
		name string
		path string
		got  func(r *http.Request) command.DeviceToken
	}{
		{"login", "/api/v1/auth/login", func(r *http.Request) command.DeviceToken {
			return loginCommandOf(r, LoginRequest{}, email.Address{}).DeviceToken
		}},
		{"login/company", "/api/v1/auth/login/company", func(r *http.Request) command.DeviceToken {
			return chooseCompanyCommandOf(r, CompanyChoiceRequest{}).DeviceToken
		}},
		{"login/mfa (the second step)", "/api/v1/auth/login/mfa", func(r *http.Request) command.DeviceToken {
			return mfaLoginCommandOf(r, MfaCodeRequest{}).DeviceToken
		}},
		{"login/mfa/enrolment/confirmation", "/api/v1/auth/login/mfa/enrolment/confirmation", func(r *http.Request) command.DeviceToken {
			return mfaEnrolmentConfirmCommandOf(r, MfaCodeRequest{}).DeviceToken
		}},
		// step-up and every /auth/me/mfa* code route read the signed-in session through one function
		// (TestDeviceToken_EverySignedInRouteReadsTheSessionThroughOneFunction pins that they all do).
		{"auth/step-up", "/api/v1/auth/step-up", signedInDevice},
		{"auth/me/mfa/enrolment", "/api/v1/auth/me/mfa/enrolment", signedInDevice},
		{"auth/me/mfa/enrolment/confirmation", "/api/v1/auth/me/mfa/enrolment/confirmation", signedInDevice},
		{"auth/me/mfa/recovery-codes", "/api/v1/auth/me/mfa/recovery-codes", signedInDevice},
	}
	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, rt.path, nil)
			r.Header.Set(DeviceTokenHeader, token)
			if got := rt.got(r); got.Reveal() != token {
				t.Fatalf("the route passed %q on, want the header's token", got.Reveal())
			}
			bare := httptest.NewRequestWithContext(t.Context(), http.MethodPost, rt.path, nil)
			if got := rt.got(bare); got != "" {
				t.Fatalf("a request with no header passed %q on", got.Reveal())
			}
		})
	}
}

// signedInDevice is the device token the signed-in session of a request carries.
func signedInDevice(r *http.Request) command.DeviceToken {
	r = r.WithContext(authn.WithClaims(r.Context(), &jwt.Claims{
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: "11111111-1111-4111-8111-111111111111"}, FamilyID: "family-1",
	}))
	s, ok := signedInSession(httptest.NewRecorder(), r)
	if !ok {
		return "(no session)"
	}
	return s.Device
}

// A sign-in that opens a session answers device_token from the session step, through one writer shared by
// the login, the company choice, the second step and the enrolment confirmation; a refresh or a switch (no
// token in the result) answers none.
func TestDeviceToken_ASessionAnswersItAndOnlyWhenThereIsOne(t *testing.T) {
	t.Parallel()
	body := func(out command.LoginResult) string {
		rec := httptest.NewRecorder()
		writeSession(rec, out)
		return rec.Body.String()
	}
	if got := body(command.LoginResult{DeviceToken: "v1.a.1.b"}); !strings.Contains(got, `"device_token":"v1.a.1.b"`) {
		t.Fatalf("a full sign-in's answer: %s", got)
	}
	if got := body(command.LoginResult{}); strings.Contains(got, "device_token") {
		t.Fatalf("an answer with no token still names the field: %s", got)
	}
}

// Every signed-in route that takes a code reads its session through signedInSession, the one function that
// reads the header: a handler that read the session another way would lose the header with no test failing.
func TestDeviceToken_EverySignedInRouteReadsTheSessionThroughOneFunction(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "mfa_me_http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"handleStepUp", "handleMeMfaEnrolment", "handleMeMfaEnrolmentConfirmation", "handleMfaRecoveryCodes"} {
		var fn *ast.FuncDecl
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
				fn = fd
			}
		}
		if fn == nil {
			t.Fatalf("%s not found: renamed? update this test with it", name)
		}
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "signedInSession" {
					found = true
				}
			}
			return true
		})
		if !found {
			t.Errorf("%s does not read its session through signedInSession: the X-Device-Token header is lost", name)
		}
	}
}

// The self confirmation answers the codes and nothing else: no token, no cookie, never cached.
func TestWriteRecoveryCodes_AnswersTheCodesOnly(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeRecoveryCodes(rec, command.RecoveryCodes{"aaaa", "bbbb"})
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != `{"recovery_codes":["aaaa","bbbb"]}` {
		t.Fatalf("%d %s", rec.Code, body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("headers %v", rec.Header())
	}
}
