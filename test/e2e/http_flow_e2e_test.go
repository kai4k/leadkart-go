//go:build integration && e2e

// arch-test:no-timeout-needed — the fixture builds its database with a bounded context; per-request HTTP uses t.Context().

// HTTP-level contract test for the Identity Week-5 surface.
//
// Composes the same auth flow as command/flow_integration_test.go but
// through net/http via httptest.Server — proves the JSON wire shape
// agrees with the .NET LeadKart Web API for blob-compatible client
// reuse.

package e2e

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
)

func TestHTTPFlow_RegisterLoginRefreshLogout(t *testing.T) {
	t.Parallel()
	pool := hosttest.StartWiredPostgresForHTTP(t)

	cfg := config.AppConfig{
		// A test process: the ephemeral MFA key is allowed; the staff mode is optional, so no fixture
		// operator is asked a second factor it was never given.
		Env: config.EnvTest, Identity: config.IdentityConfig{StaffMfa: config.StaffMfaOptional},
		JWT: config.JWTConfig{
			KeyID:      "test-k1",
			SigningKey: "0123456789abcdef0123456789abcdef",
		},
		Refresh: config.RefreshConfig{
			AbsoluteTTL: 14 * 24 * time.Hour,
		},
	}
	now := func() time.Time { return time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC) }

	hybrid := hosttest.NewTestHybridCache(t)
	wiring, err := host.WireIdentity(host.NewHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}

	srv := httptest.NewServer(host.NewServer(hosttest.SilentLogger(), wiring.App, platformapp.Application{}, host.WireInventory(hosttest.DepsOf(pool, nil)), crmapp.Application{}, host.WireTasks(hosttest.DepsOf(pool, nil)), host.WireDispatch(hosttest.DepsOf(pool, nil)), host.WireOrders(hosttest.DepsOf(pool, nil)), host.WireNotifications(hosttest.DepsOf(pool, nil)), host.WireCompanySettings(hosttest.DepsOf(pool, nil)), wiring.Issuer, wiring.StampValidator))
	t.Cleanup(srv.Close)

	fk := faketest.New(t)
	adminEmail, adminPass := fk.Email("http-admin"), fk.Password()
	full := ids.NewV7().String()
	registerSlug := "http-acme-" + full[len(full)-8:]

	// 1. Register tenant.
	// Tenant registration is operator-only (ADR 0053/0068 D6).
	opTok := hosttest.MintOperatorJWT(t, hosttest.WiredFixture(pool, wiring), "", []string{permission.IdentityPermissions.Platform.TenantsCreate}, true)
	reg := hosttest.PostJSONWithBearer(t, srv.URL+"/api/v1/tenants", opTok, ports.RegisterTenantRequest{
		Slug:           registerSlug,
		LegalName:      "HTTP Acme Pharma Pvt Ltd",
		DisplayName:    "HTTP Acme",
		AdminEmail:     adminEmail,
		AdminPassword:  adminPass,
		AdminFirstName: "HTTP",
		AdminLastName:  "Admin",
	})
	if reg.Status != http.StatusCreated {
		t.Fatalf("Register: status %d body %s", reg.Status, reg.Body)
	}
	var regResp ports.RegisterTenantResponse
	if err := json.Unmarshal(reg.Body, &regResp); err != nil {
		t.Fatalf("Register decode: %v", err)
	}
	if regResp.TenantID == "" || regResp.PersonID == "" || regResp.MembershipID == "" {
		t.Fatalf("Register empty IDs: %+v", regResp)
	}

	// 2. Login.
	login := hosttest.PostJSON(t, srv.URL+"/api/v1/auth/login", ports.LoginRequest{
		Email:       adminEmail,
		Password:    adminPass,
		DeviceLabel: "iPhone 15 / Safari",
	})
	if login.Status != http.StatusOK {
		t.Fatalf("Login: status %d body %s", login.Status, login.Body)
	}
	var loginResp ports.LoginResponse
	if err := json.Unmarshal(login.Body, &loginResp); err != nil {
		t.Fatalf("Login decode: %v", err)
	}
	if loginResp.AccessToken == "" || loginResp.RefreshToken == "" {
		t.Fatalf("Login empty tokens: %+v", loginResp)
	}
	if loginResp.TokenType != "Bearer" {
		t.Fatalf("Login token_type: got %q want Bearer", loginResp.TokenType)
	}

	// 3. Refresh.
	refresh := hosttest.PostJSON(t, srv.URL+"/api/v1/auth/refresh", ports.RefreshRequest{
		RefreshToken: loginResp.RefreshToken,
	})
	if refresh.Status != http.StatusOK {
		t.Fatalf("Refresh: status %d body %s", refresh.Status, refresh.Body)
	}
	var refreshResp ports.LoginResponse
	if err := json.Unmarshal(refresh.Body, &refreshResp); err != nil {
		t.Fatalf("Refresh decode: %v", err)
	}
	if refreshResp.AccessToken == loginResp.AccessToken {
		t.Fatal("Refresh returned identical access token")
	}
	if refreshResp.RefreshToken == loginResp.RefreshToken {
		t.Fatal("Refresh returned identical refresh token")
	}

	// 4. Replay original (consumed) token → 401 refresh_rejected,
	//    revokes family per RFC 9700 §4.13.
	replay := hosttest.PostJSON(t, srv.URL+"/api/v1/auth/refresh", ports.RefreshRequest{
		RefreshToken: loginResp.RefreshToken,
	})
	if replay.Status != http.StatusUnauthorized {
		t.Fatalf("Replay status: got %d want 401", replay.Status)
	}
	var replayErr ports.ErrorResponse
	if err := json.Unmarshal(replay.Body, &replayErr); err != nil {
		t.Fatalf("Replay decode: %v", err)
	}
	if replayErr.Error != "refresh_rejected" {
		t.Fatalf("Replay error: got %q want refresh_rejected", replayErr.Error)
	}

	// 5. Logout — idempotent on now-revoked family.
	logout := hosttest.PostJSON(t, srv.URL+"/api/v1/auth/logout", ports.LogoutRequest{
		RefreshToken: refreshResp.RefreshToken,
		Reason:       "user-logout",
	})
	if logout.Status != http.StatusNoContent {
		t.Fatalf("Logout status: got %d want 204 body %s", logout.Status, logout.Body)
	}
}

func TestHTTPFlow_LoginInvalidCredentials_Returns401(t *testing.T) {
	t.Parallel()
	pool := hosttest.StartWiredPostgresForHTTP(t)
	cfg := config.AppConfig{
		// A test process: the ephemeral MFA key is allowed; the staff mode is optional, so no fixture
		// operator is asked a second factor it was never given.
		Env: config.EnvTest, Identity: config.IdentityConfig{StaffMfa: config.StaffMfaOptional},
		JWT: config.JWTConfig{
			KeyID:      "test-k1",
			SigningKey: "0123456789abcdef0123456789abcdef",
		},
		Refresh: config.RefreshConfig{
			AbsoluteTTL: 14 * 24 * time.Hour,
		},
	}
	now := func() time.Time { return time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC) }
	hybrid := hosttest.NewTestHybridCache(t)
	wiring, err := host.WireIdentity(host.NewHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	srv := httptest.NewServer(host.NewServer(hosttest.SilentLogger(), wiring.App, platformapp.Application{}, host.WireInventory(hosttest.DepsOf(pool, nil)), crmapp.Application{}, host.WireTasks(hosttest.DepsOf(pool, nil)), host.WireDispatch(hosttest.DepsOf(pool, nil)), host.WireOrders(hosttest.DepsOf(pool, nil)), host.WireNotifications(hosttest.DepsOf(pool, nil)), host.WireCompanySettings(hosttest.DepsOf(pool, nil)), wiring.Issuer, wiring.StampValidator))
	t.Cleanup(srv.Close)

	resp := hosttest.PostJSON(t, srv.URL+"/api/v1/auth/login", ports.LoginRequest{
		Email:    faketest.New(t).Email("nobody"),
		Password: "anything",
	})
	if resp.Status != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401 body %s", resp.Status, resp.Body)
	}
	var errResp ports.ErrorResponse
	if err := json.Unmarshal(resp.Body, &errResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if errResp.Error != "invalid_credentials" {
		t.Fatalf("error code: got %q want invalid_credentials", errResp.Error)
	}
}

// ----- HTTP test helpers -----------------------------------------------------
