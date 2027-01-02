package ports_test

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

func TestCreateImpersonationSession_UnknownCompanyIs404(t *testing.T) {
	t.Parallel()
	issuer, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "k", Secret: []byte("0123456789abcdef0123456789abcdef")}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a := capabilitiesApp(t)
	a.Commands.CreateImpersonationSession = command.NewCreateImpersonationSessionHandler(
		identitytest.NewImpersonationMemoryStore(time.Now), inlineUoW{}, droppedEvents{}, tenanttest.NewFakeRepository(), issuer, time.Now, func() string { return "s" })
	op := azClaims(permission.IdentityPermissions.Platform.ImpersonationManage)
	op.TenantSlug, op.IsPlatform = authn.PlatformTenantSlug, true
	rec := azServeApp(t, a, op, "POST", "/api/v1/platform/impersonation/sessions", `{"target_tenant_id":"`+azOther+`","reason":"support ticket 4711"}`)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "tenant_not_found") {
		t.Fatalf("got %d %s, want 404 tenant_not_found", rec.Code, rec.Body)
	}
}

func TestCreateImpersonationSession_ShortReasonIs422(t *testing.T) {
	t.Parallel()
	issuer, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "k", Secret: []byte("0123456789abcdef0123456789abcdef")}, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a := capabilitiesApp(t)
	tenants := tenanttest.NewFakeRepository()
	if err := tenants.Add(t.Context(), azCompany(t)); err != nil {
		t.Fatal(err)
	}
	a.Commands.CreateImpersonationSession = command.NewCreateImpersonationSessionHandler(
		identitytest.NewImpersonationMemoryStore(time.Now), inlineUoW{}, droppedEvents{}, tenants, issuer, time.Now, func() string { return "s" })
	op := azClaims(permission.IdentityPermissions.Platform.ImpersonationManage)
	op.TenantSlug, op.IsPlatform = authn.PlatformTenantSlug, true
	rec := azServeApp(t, a, op, "POST", "/api/v1/platform/impersonation/sessions", `{"target_tenant_id":"`+azTenant+`","reason":"short"}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "impersonation_invalid") {
		t.Fatalf("got %d %s, want 422 impersonation_invalid", rec.Code, rec.Body)
	}
}

// The web's clock may be wrong or asleep: the list says how long is left by the server's clock.
func TestListImpersonationSessions_SaysSecondsLeft(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(time.Now)
	s, err := impersonation.NewSession("6b1d6b5e-0000-4000-8000-000000000001", azClaims().Subject, azTenant, "support ticket 4711", 10*time.Minute, time.Now()) // arch-test:wall-clock, the handler reads the real clock
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	a := capabilitiesApp(t)
	a.Queries.ListImpersonationSessions = query.NewListImpersonationSessionsHandler(store, tenanttest.NewFakeRepository())
	op := azClaims(permission.IdentityPermissions.Platform.ImpersonationManage)
	op.TenantSlug, op.IsPlatform = authn.PlatformTenantSlug, true
	rec := azServeApp(t, a, op, "GET", "/api/v1/platform/impersonation/sessions", "")
	var out struct {
		Sessions []struct {
			ExpiresInSeconds int `json:"expires_in_seconds"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Sessions) != 1 {
		t.Fatalf("got %d %s, want one session", rec.Code, rec.Body)
	}
	if got := out.Sessions[0].ExpiresInSeconds; got < 540 || got > 600 {
		t.Fatalf("expires_in_seconds = %d, want about 600", got)
	}
}

// ADR 0078: no emailed-link flow is served; the four routes are unknown.
func TestEmailLinkRoutesAreGone(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"request-password-reset", "reset-password", "request-email-change", "confirm-email-change"} {
		if rec := azServe(t, azClaims(), "POST", "/api/v1/auth/"+path, `{}`); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d %s, want 404", path, rec.Code, rec.Body)
		}
	}
}

// An unknown person answers as a wrong password does, so empty fakes drive the refusal.
func TestChangePassword_WrongCurrentIs401(t *testing.T) {
	t.Parallel()
	a := capabilitiesApp(t)
	a.Commands.ChangePassword = command.NewChangePasswordHandler(persontest.NewFakeRepository(), logintest.NewFakeRepository(),
		refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), inlineUoW{}, passwordpolicy.Noop{}, noAttemptLimit{}, time.Now,
		func() person.SecurityStamp { return person.NewSecurityStamp(uuid.New()) })
	rec := azServeApp(t, a, azClaims(), "POST", "/api/v1/auth/change-password",
		`{"current_password":"totally-wrong-password","new_password":"Tr0ub4dor&3-newly-strong"}`)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "incorrect_current_password") {
		t.Fatalf("got %d %s, want 401 incorrect_current_password", rec.Code, rec.Body)
	}
}

type noAttemptLimit struct{}

func (noAttemptLimit) Allow(string) (bool, time.Duration) { return true, 0 }

// The banner of an impersonating operator names the session and the company acted in.
func TestCapabilities_NamesTheImpersonatedCompany(t *testing.T) {
	t.Parallel()
	tenants := tenanttest.NewFakeRepository()
	if err := tenants.Add(t.Context(), azCompany(t)); err != nil {
		t.Fatal(err)
	}
	a := capabilitiesApp(t)
	a.Queries.GetTenant = query.NewGetTenantHandler(tenants, companylicencetest.NewFakeRepository(), time.Now)
	c := azClaims()
	c.Act = &tokenclaims.ActClaim{Sub: c.Subject, SessionID: "imp-1"}
	rec := azServeApp(t, a, c, "GET", "/api/v1/auth/me/capabilities", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_id":"imp-1"`) || !strings.Contains(rec.Body.String(), `"tenant_display_name":"Acme Pharma"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

// azCompany is the company the impersonation tests act in (id azTenant).
func azCompany(t *testing.T) *tenant.Tenant {
	t.Helper()
	s, err := slug.New("acme")
	if err != nil {
		t.Fatal(err)
	}
	addr, err := email.New("owner@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	tn, err := tenant.New(tenancy.ID(azTenant), s, "Acme Pharma Pvt Ltd", "Acme Pharma", addr, bodyNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.Activate(bodyNow); err != nil {
		t.Fatal(err)
	}
	return tn
}
