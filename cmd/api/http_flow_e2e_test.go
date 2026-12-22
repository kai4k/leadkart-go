//go:build integration

// HTTP-level contract test for the Identity Week-5 surface.
//
// Composes the same auth flow as command/flow_integration_test.go but
// through net/http via httptest.Server — proves the JSON wire shape
// agrees with the .NET LeadKart Web API for blob-compatible client
// reuse.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
)

// newTestHybridCache spins an in-process miniredis + wires the
// LeadKart [cache.HybridCache] against it. Lets cmd/api integration
// tests exercise the same composition root [wireIdentity] uses in
// production (HybridCache + SecurityStampCache + Validator) without
// needing a real Redis container.
func newTestHybridCache(t *testing.T) *cache.HybridCache {
	t.Helper()
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{
		L1MaxItems: 1000,
		L2:         cli,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(hc.Close)
	return hc
}

// depsOf is the host dependencies a fixture wires one module with: the pool and the clock, no cache
// and no logger. A nil clock is the real one: the Orders constructors refuse a nil one.
func depsOf(pool *pgxpool.Pool, now func() time.Time) hostDeps {
	if now == nil {
		now = time.Now
	}
	return newHostDeps(pool, nil, nil, now)
}

func TestHTTPFlow_RegisterLoginRefreshLogout(t *testing.T) {
	t.Parallel()
	pool := startWiredPostgresForHTTP(t)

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

	hybrid := newTestHybridCache(t)
	wiring, err := wireIdentity(newHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}

	srv := httptest.NewServer(newServer(silentLogger(), wiring.App, platformapp.Application{}, wireInventory(depsOf(pool, nil)), crmapp.Application{}, wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, nil)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)), wiring.Issuer, wiring.StampValidator))
	t.Cleanup(srv.Close)

	full := ids.NewV7().String()
	registerSlug := "http-acme-" + full[len(full)-8:]

	// 1. Register tenant.
	// Tenant registration is operator-only (ADR 0053/0068 D6).
	opTok := mintOperatorJWT(t, wiredFixture(pool, wiring), "", []string{permission.IdentityPermissions.Platform.TenantsCreate}, true)
	reg := postJSONWithBearer(t, srv.URL+"/api/v1/tenants", opTok, ports.RegisterTenantRequest{
		Slug:           registerSlug,
		LegalName:      "HTTP Acme Pharma Pvt Ltd",
		DisplayName:    "HTTP Acme",
		AdminEmail:     "http-admin@flow.test",
		AdminPassword:  "Correct-Horse-Battery-9!",
		AdminFirstName: "HTTP",
		AdminLastName:  "Admin",
	})
	if reg.status != http.StatusCreated {
		t.Fatalf("Register: status %d body %s", reg.status, reg.body)
	}
	var regResp ports.RegisterTenantResponse
	if err := json.Unmarshal(reg.body, &regResp); err != nil {
		t.Fatalf("Register decode: %v", err)
	}
	if regResp.TenantID == "" || regResp.PersonID == "" || regResp.MembershipID == "" {
		t.Fatalf("Register empty IDs: %+v", regResp)
	}

	// 2. Login.
	login := postJSON(t, srv.URL+"/api/v1/auth/login", ports.LoginRequest{
		Email:       "http-admin@flow.test",
		Password:    "Correct-Horse-Battery-9!",
		DeviceLabel: "iPhone 15 / Safari",
	})
	if login.status != http.StatusOK {
		t.Fatalf("Login: status %d body %s", login.status, login.body)
	}
	var loginResp ports.LoginResponse
	if err := json.Unmarshal(login.body, &loginResp); err != nil {
		t.Fatalf("Login decode: %v", err)
	}
	if loginResp.AccessToken == "" || loginResp.RefreshToken == "" {
		t.Fatalf("Login empty tokens: %+v", loginResp)
	}
	if loginResp.TokenType != "Bearer" {
		t.Fatalf("Login token_type: got %q want Bearer", loginResp.TokenType)
	}

	// 3. Refresh.
	refresh := postJSON(t, srv.URL+"/api/v1/auth/refresh", ports.RefreshRequest{
		RefreshToken: loginResp.RefreshToken,
	})
	if refresh.status != http.StatusOK {
		t.Fatalf("Refresh: status %d body %s", refresh.status, refresh.body)
	}
	var refreshResp ports.LoginResponse
	if err := json.Unmarshal(refresh.body, &refreshResp); err != nil {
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
	replay := postJSON(t, srv.URL+"/api/v1/auth/refresh", ports.RefreshRequest{
		RefreshToken: loginResp.RefreshToken,
	})
	if replay.status != http.StatusUnauthorized {
		t.Fatalf("Replay status: got %d want 401", replay.status)
	}
	var replayErr ports.ErrorResponse
	if err := json.Unmarshal(replay.body, &replayErr); err != nil {
		t.Fatalf("Replay decode: %v", err)
	}
	if replayErr.Error != "refresh_rejected" {
		t.Fatalf("Replay error: got %q want refresh_rejected", replayErr.Error)
	}

	// 5. Logout — idempotent on now-revoked family.
	logout := postJSON(t, srv.URL+"/api/v1/auth/logout", ports.LogoutRequest{
		RefreshToken: refreshResp.RefreshToken,
		Reason:       "user-logout",
	})
	if logout.status != http.StatusNoContent {
		t.Fatalf("Logout status: got %d want 204 body %s", logout.status, logout.body)
	}
}

func TestHTTPFlow_LoginInvalidCredentials_Returns401(t *testing.T) {
	t.Parallel()
	pool := startWiredPostgresForHTTP(t)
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
	hybrid := newTestHybridCache(t)
	wiring, err := wireIdentity(newHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	srv := httptest.NewServer(newServer(silentLogger(), wiring.App, platformapp.Application{}, wireInventory(depsOf(pool, nil)), crmapp.Application{}, wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, nil)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)), wiring.Issuer, wiring.StampValidator))
	t.Cleanup(srv.Close)

	resp := postJSON(t, srv.URL+"/api/v1/auth/login", ports.LoginRequest{
		Email:    "nobody@nowhere.test",
		Password: "anything",
	})
	if resp.status != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401 body %s", resp.status, resp.body)
	}
	var errResp ports.ErrorResponse
	if err := json.Unmarshal(resp.body, &errResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if errResp.Error != "invalid_credentials" {
		t.Fatalf("error code: got %q want invalid_credentials", errResp.Error)
	}
}

// ----- HTTP test helpers -----------------------------------------------------

type httpResp struct {
	status int
	body   []byte
	// header is the response header (set by the fixture helpers that go through doWithHeaders).
	header http.Header
}

func postJSON(t *testing.T, url string, body interface{}) httpResp {
	t.Helper()
	buf := &bytes.Buffer{}
	if err := json.NewEncoder(buf).Encode(body); err != nil {
		t.Fatalf("encode body: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return httpResp{status: resp.StatusCode, body: respBody}
}

// startWiredPostgresForHTTP gives the test its own database, a copy of the migrated template on the
// binary's one Postgres server, and answers a pool of the non-superuser application role: the
// privileges production gets, with nothing shared with another test.
func startWiredPostgresForHTTP(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	db := apiDB.Database(t)
	pool, err := pgxpool.New(ctx, db.AppDSN)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	ownerDSNs.Store(pool, db.OwnerDSN)
	return pool
}

// ownerDSNs maps a fixture's application pool to the owner connection string of its database,
// for the few proofs that must change the schema itself (a trigger that makes one statement
// fail on purpose). The application role cannot do that, and nothing else should.
var ownerDSNs sync.Map
