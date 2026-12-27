package ports_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// The refusals are produced by the first read each handler makes, so each case is only the mapping.
type (
	refusingRouter struct {
		command.AuthRouter
		err error
	}
	refusingFamilies struct {
		refreshtoken.Repository
		err error
	}
	unusedLogins  struct{ login.Repository }
	unusedPhantom struct{ command.PhantomFailureCounter }
	allowAll      struct{ command.AttemptLimiter }
)

func (r refusingRouter) ResolveByEmail(context.Context, email.Address) (*person.Person, []signin.Candidate, error) {
	return nil, nil, r.err
}

func (f refusingFamilies) GetByTokenHash(context.Context, refreshtoken.TokenHash) (*refreshtoken.Family, error) {
	return nil, f.err
}

func postRefused(t *testing.T, a app.Application, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, tokenVerifier{}, stubStampValidator{})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body)))
	return w
}

func requireRefusal(t *testing.T, w *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("got %d %s, want %d with %q", w.Code, w.Body, status, want)
	}
}

func TestSignInRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"captcha":                  {command.ErrCaptchaInvalid, 422, ports.ErrCodeCaptchaInvalid},
		"captcha needed":           {command.ErrCaptchaRequired, 422, ports.ErrCodeCaptchaRequired},
		"locked":                   {command.ErrAccountLocked, 423, ports.ErrCodeAccountLocked},
		"credentials":              {command.ErrInvalidCredentials, 401, ports.ErrCodeInvalidCredentials},
		"person suspended":         {command.ErrAccountSuspended, 403, ports.ErrCodeAccountSuspended},
		"membership switched off":  {command.ErrMembershipSwitchedOff, 403, ports.ErrCodeMembershipSwitchedOff},
		"temporary password":       {command.ErrTemporaryPasswordExpired, 403, ports.ErrCodeTemporaryPasswordExpired},
		"company suspended":        {command.ErrTenantSuspended, 403, ports.ErrCodeTenantSuspended},
		"company not active":       {command.ErrTenantNotActive, 403, ports.ErrCodeTenantNotActive},
		"too many attempts":        {&signin.TooManyAttemptsError{RetryAfter: time.Second}, 429, ports.ErrCodeRateLimited},
		"password hashing is full": {argon2.ErrBusy, 503, ports.ErrCodeServiceBusy},
		"anything else":            {errors.New("database gone"), 500, "internal"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := app.Application{Commands: app.Commands{Login: command.NewLoginHandler(
				refusingRouter{err: tc.err}, unusedLogins{}, nil, nil, nil, nil, nil, time.Now, time.Hour, time.Hour, "",
				func() refreshtoken.FamilyID { return "" }, func() refreshtoken.TokenID { return "" }, unusedPhantom{}, inlineUoW{},
			)}}
			requireRefusal(t, postRefused(t, a, "/api/v1/auth/login", `{"email":"a@example.test","password":"x"}`), tc.status, tc.code)
		})
	}
}

func TestLoginChallenge_WithoutACaptchaConfiguredIs404(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), app.Application{}, tokenVerifier{}, stubStampValidator{})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/auth/login/challenges", nil))
	requireRefusal(t, w, http.StatusNotFound, ports.ErrCodeCaptchaNotConfigured)
}

func TestRefreshRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		reason string
	}{
		"expired":            {command.ErrSessionExpired, ports.RefreshReasonSessionExpired},
		"replaced":           {command.ErrSessionReplaced, ports.RefreshReasonSessionReplaced},
		"company suspended":  {command.ErrTenantSuspended, ports.RefreshReasonTenantSuspended},
		"company not active": {command.ErrTenantNotActive, ports.RefreshReasonTenantNotActive},
		"temporary password": {command.ErrTemporaryPasswordExpired, ports.RefreshReasonTemporaryPasswordExpired},
		"anything refused":   {command.ErrRefreshRejected, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := app.Application{Commands: app.Commands{Refresh: command.NewRefreshHandler(
				refusingFamilies{err: tc.err}, nil, unusedLogins{}, nil, nil, nil, nil, allowAll{}, time.Now, time.Hour, time.Hour, 0,
				make([]byte, refreshmint.SuccessorKeyLen), func() refreshtoken.TokenID { return "" }, inlineUoW{},
			)}}
			w := postRefused(t, a, "/api/v1/auth/refresh", `{"refresh_token":"abc"}`)
			requireRefusal(t, w, 401, ports.ErrCodeRefreshRejected)
			if tc.reason == "" && strings.Contains(w.Body.String(), `"reason"`) {
				t.Fatalf("a plain refusal must name no reason: %s", w.Body)
			}
			if tc.reason != "" && !strings.Contains(w.Body.String(), `"reason":"`+tc.reason+`"`) {
				t.Fatalf("got %s, want reason %s", w.Body, tc.reason)
			}
		})
	}
}

type unreadCompanies struct{ query.SignInCompanyReader }

// ADR 0079: the company choice's own refusals on the wire, both decided before any read.
func TestCompanyChoiceRefusals(t *testing.T) {
	t.Parallel()
	iss, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "k", Secret: []byte("0123456789abcdef0123456789abcdef")}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := iss.IssueCompanyChoice(jwt.CompanyChoiceArgs{PersonID: "p", SecurityStamp: "s", Offered: []string{"m-offered"}})
	if err != nil {
		t.Fatal(err)
	}
	login := command.NewLoginHandler(
		refusingRouter{}, unusedLogins{}, nil, nil, nil, nil, iss, time.Now, time.Hour, time.Hour, "",
		func() refreshtoken.FamilyID { return "" }, func() refreshtoken.TokenID { return "" }, unusedPhantom{}, inlineUoW{},
	)
	a := app.Application{
		Commands: app.Commands{ChooseCompany: login.NewChooseCompany(everyAttempt{})},
		Queries:  app.Queries{CompanyChoices: query.NewCompanyChoicesHandler(iss, unreadCompanies{}, everyAttempt{})},
	}
	for _, path := range []string{"/api/v1/auth/login/companies", "/api/v1/auth/login/company"} {
		requireRefusal(t, postRefused(t, a, path, `{"company_choice_token":"garbage","membership_id":"m-offered"}`), 401, ports.ErrCodeCompanyChoiceExpired)
	}
	w := postRefused(t, a, "/api/v1/auth/login/company", `{"company_choice_token":"`+token+`","membership_id":"m-other"}`)
	requireRefusal(t, w, 422, `"membership_id":["`+ports.FieldCodeNotOffered+`"]`)
}
