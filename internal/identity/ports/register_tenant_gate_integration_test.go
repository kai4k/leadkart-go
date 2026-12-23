//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestHTTP_RegisterTenant_RequiresPlatformOperator — tenant onboarding is
// operator-only (ADR 0053 "no public sign-up surface"; ADR 0068 D6).
func TestHTTP_RegisterTenant_RequiresPlatformOperator(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	body := ports.RegisterTenantRequest{Slug: "gate-co", LegalName: "Gate Co Pvt Ltd", DisplayName: "Gate",
		AdminEmail: "gate-admin@http.test", AdminPassword: "Gate-Admin-2026!x", AdminFirstName: "Gate", AdminLastName: "Admin"}
	if resp := f.PostJSON(t, "/api/v1/tenants", body); resp.Status != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d, want 401", resp.Status)
	}
	member := f.RegisterAndLogin(t, "notop")
	if resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants", member.AccessToken, body); resp.Status != http.StatusForbidden {
		t.Fatalf("tenant admin: %d, want 403", resp.Status)
	}
	op := f.MintPlatformTokenWith(t, nil, true)
	if resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants", op, body); resp.Status != http.StatusCreated {
		t.Fatalf("platform super user: %d %s, want 201", resp.Status, resp.Body)
	}
}
