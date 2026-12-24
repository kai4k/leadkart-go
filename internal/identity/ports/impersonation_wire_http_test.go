package ports_test

import (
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

// The banner of an impersonating operator names the session and the company acted in.
func TestCapabilities_NamesTheImpersonatedCompany(t *testing.T) {
	t.Parallel()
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
	tenants := tenanttest.NewFakeRepository()
	if err := tenants.Add(t.Context(), tn); err != nil {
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
