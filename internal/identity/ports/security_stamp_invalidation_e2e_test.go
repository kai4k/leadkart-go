//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context();
// fast-path polling loop is bounded by invalidationFastPathBudget (15s).
//
// arch-test:no-synctest — synctest is N/A here; the test exercises the
// full HTTP roundtrip + Watermill subscriber + DB write path, which
// crosses driver boundaries that testing/synctest's virtual clock
// cannot model (the SQL driver + the HTTP transport own their own
// real-time deadlines).

// End-to-end test that closes the full PUB/SUB + cache-invalidation
// loop for the SecurityStampCache:
//
//  1. Register tenant + login → access token T1 with security_stamp S1.
//  2. GET /api/v1/auth/sessions with T1 → 200. This warms the
//     SecurityStampCache with S1.
//  3. POST /api/v1/auth/change-password with T1 → 204. The handler
//     rotates the Person's stamp to S2 + writes
//     PersonPasswordChangedV1 to the outbox.
//  4. The outbox forwarder publishes to the gochannel pubsub. The
//     subscriber router routes to RevokeFamiliesOnSecurityChange,
//     which (a) invalidates the SecurityStampCache for the Person and
//     (b) revokes every active refresh-token family.
//  5. GET /api/v1/auth/sessions with the SAME T1 → 401 stale_token.
//     The middleware reads the cache (now empty), falls through to
//     Postgres, gets S2, sees S1 ≠ S2, and fails closed.
//
// The "fast path" assertion: step 5 must hit 401 well within the
// SecurityStampCache's 30s TTL. The TTL is the safety-net fallback;
// the subscriber-driven invalidation is the canonical close. Per the
// audit-checklist.md §12b "proof-of-cache test" canon, a test that
// only proves the TTL fallback also passes when the invalidation is
// silently broken — so we tighten the assertion.

package ports_test

import (
	"encoding/json"
	"io"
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
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
)

func TestSecurityStampInvalidation_PasswordChange_Returns401WithinFastPath(t *testing.T) {
	t.Parallel()
	pool := hosttest.StartWiredPostgresForHTTP(t)
	hybrid := hosttest.NewTestHybridCache(t)

	cfg := config.AppConfig{
		// A test process: the ephemeral MFA key is allowed; the staff mode is optional, so no fixture
		// operator is asked a second factor it was never given.
		Env: config.EnvTest, Identity: config.IdentityConfig{StaffMfa: config.StaffMfaOptional},
		JWT: config.JWTConfig{
			KeyID:      "test-k1",
			SigningKey: "0123456789abcdef0123456789abcdef",
		},
		Refresh: config.RefreshConfig{AbsoluteTTL: 14 * 24 * time.Hour},
	}
	now := func() time.Time { return time.Date(2026, 5, 8, 12, 0, 0, 0, time.UTC) }

	wiring, err := host.WireIdentity(host.NewHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}

	hosttest.StartStampCascade(t, pool, wiring)

	srv := httptest.NewServer(host.NewServer(hosttest.SilentLogger(), wiring.App, platformapp.Application{}, host.WireInventory(hosttest.DepsOf(pool, nil)), crmapp.Application{}, host.WireTasks(hosttest.DepsOf(pool, nil)), host.WireDispatch(hosttest.DepsOf(pool, nil)), host.WireOrders(hosttest.DepsOf(pool, nil)), host.WireNotifications(hosttest.DepsOf(pool, nil)), host.WireCompanySettings(hosttest.DepsOf(pool, nil)), wiring.Issuer, wiring.StampValidator))
	t.Cleanup(srv.Close)

	// 1. Register tenant.
	full := ids.NewV7().String()
	regSlug := "stamp-flow-" + full[len(full)-8:]
	regEmail := "stamp-admin-" + full[len(full)-8:] + "@flow.test"
	const password = "Correct-Horse-Battery-9!"
	// Tenant registration is operator-only (ADR 0053/0068 D6).
	opTok := hosttest.MintOperatorJWT(t, hosttest.WiredFixture(pool, wiring), "", []string{permission.IdentityPermissions.Platform.TenantsCreate}, true)
	if r := hosttest.PostJSONWithBearer(t, srv.URL+"/api/v1/tenants", opTok, ports.RegisterTenantRequest{
		Slug:           regSlug,
		LegalName:      "Stamp Flow Pharma Pvt Ltd",
		DisplayName:    "Stamp Flow",
		AdminEmail:     regEmail,
		AdminPassword:  password,
		AdminFirstName: "Stamp",
		AdminLastName:  "Admin",
	}); r.Status != http.StatusCreated {
		t.Fatalf("register: status %d body %s", r.Status, r.Body)
	}

	// The admin holds a temporary credential; this test is about the stamp, not the forced change.
	identitytest.ClearMustChangePassword(t, pool, regEmail)

	// 2. Login → access token T1, security_stamp S1.
	loginResp := hosttest.PostJSON(t, srv.URL+"/api/v1/auth/login", ports.LoginRequest{
		Email:       regEmail,
		Password:    password,
		DeviceLabel: "Stamp Test",
	})
	if loginResp.Status != http.StatusOK {
		t.Fatalf("login: status %d body %s", loginResp.Status, loginResp.Body)
	}
	var login ports.LoginResponse
	if err := json.Unmarshal(loginResp.Body, &login); err != nil {
		t.Fatalf("login decode: %v", err)
	}
	if login.AccessToken == "" {
		t.Fatal("login returned empty access token")
	}

	// 3. Warm the SecurityStampCache by hitting an authenticated route.
	if got := getWithBearer(t, srv.URL+"/api/v1/auth/sessions", login.AccessToken); got.Status != http.StatusOK {
		t.Fatalf("warm sessions: status %d body %s (cache should warm to S1)", got.Status, got.Body)
	}

	// 4. ChangePassword rotates the Person's stamp + emits
	//    PersonPasswordChangedV1 to the outbox. Per the EDA cascade,
	//    forwarder → router → subscriber.Invalidate(cache) → revoke
	//    families. Both halves complete well under the 30s cache TTL.
	cpResp := hosttest.PostJSONWithBearer(t, srv.URL+"/api/v1/auth/change-password", login.AccessToken,
		ports.ChangePasswordRequest{
			CurrentPassword: password,
			NewPassword:     password + " v2",
		})
	if cpResp.Status != http.StatusNoContent {
		t.Fatalf("change-password: status %d body %s", cpResp.Status, cpResp.Body)
	}

	// 5. Poll: the SAME T1 should start failing 401 stale_token within
	//    the fast-path budget. The subscriber's all-or-nothing
	//    semantics (return error on Invalidate failure → Watermill
	//    retry) guarantees the cache is reliably clean by the time
	//    family revocation runs; once families are revoked, the
	//    handler returns nil and the message is acked. The next
	//    /sessions request post-ack hits cache miss → factory → S2 →
	//    IsFresh(S1, S2) = false → 401 stale_token.
	deadline := time.Now().Add(hosttest.InvalidationFastPathBudget)
	var sawStale bool
	var lastStatus int
	var lastBody []byte
	// arch-test:wait-justified — bounded poll for the async security-stamp invalidation; synctest is N/A because the path requires the real HTTP roundtrip + downstream subscriber + DB write
	for time.Now().Before(deadline) {
		got := getWithBearer(t, srv.URL+"/api/v1/auth/sessions", login.AccessToken)
		lastStatus = got.Status
		lastBody = got.Body
		if got.Status == http.StatusUnauthorized {
			var er ports.ErrorResponse
			if err := json.Unmarshal(got.Body, &er); err == nil && er.Error == "stale_token" {
				sawStale = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond) // arch-test:wait-justified — poll interval inside deadline-bounded loop awaiting async EDA cascade (forwarder→router→subscriber)
	}
	if !sawStale {
		t.Fatalf(
			"expected 401 stale_token within %s of password change "+
				"(invalidation cascade broken — TTL fallback would still pass after 30s, "+
				"but the fast path is what proves the subscriber's all-or-nothing "+
				"Invalidate→retry→family-revoke contract). last status %d body %s",
			hosttest.InvalidationFastPathBudget, lastStatus, lastBody)
	}
}

// getWithBearer issues a GET with the bearer token and returns the
// status + body for assertion.
func getWithBearer(t *testing.T, url, bearer string) hosttest.HttpResp {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return hosttest.HttpResp{Status: resp.StatusCode, Body: body}
}
