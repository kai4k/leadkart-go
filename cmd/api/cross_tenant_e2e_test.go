//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Cross-tenant + platform-gate end-to-end tests for the post-A.3 HTTP
// surface. Wires the FULL Identity Application against testcontainers
// Postgres + the real ServeMux via httptest, then exercises the
// security-critical paths that pure-unit tests cannot prove:
//
//   - Tenant A's JWT cannot read/write Tenant B's data
//     (RLS-enforced at the DB layer; tested through the actual
//     http handlers, not the repository).
//   - Tenant Admin cannot reach Platform-tier routes (403).
//   - Platform operator JWT bypasses the same-tenant gate.
//   - A person Active in a company cannot register another (ADR 0079: until adding opens).
//   - Impersonation session lifecycle + reason-too-short rejection.
//   - Stats endpoint reflects real DB state.
//
// Pattern follows http_flow_integration_test's testcontainers fixture
// + httptest.Server. One Postgres container per test (testcontainers-
// go default — fast enough at ~3s per fixture; isolation > shared-
// container speedup at this volume).

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// ----- Fixture --------------------------------------------------------------

// e2eFixture wires the full HTTP surface against a fresh testcontainers
// Postgres. Returned helpers:
//   - URL: httptest.Server URL.
//   - Issuer: minting platform-operator JWTs directly (no PlatformOnboarding
//     endpoint exists — operators are seeded operationally).
//   - Pool: for DB-level assertions when needed.
type e2eFixture struct {
	URL     string
	Issuer  *jwt.Issuer
	Pool    *pgxpool.Pool
	app     app.Application
	persons *adapters.PersonRepository
	// stamps is the stamp cache the route freshness gate reads; tests that rotate a
	// person's stamp and then log the person in again evict it (evictStamp), as the
	// production stamp-rotation subscriber does.
	stamps *adapters.SecurityStampCache
	// janitor writes the impersonation ends the process notices itself; a test runs a tick of it (review
	// AUD N2-4: no request path writes them).
	janitor *impersonationJanitor
	// abort, when set, cancels every request of the fixture once closed, and each request carries a
	// timeout: a rig that bounds its steps (import_conformance_e2e_test.go) sets it.
	abort <-chan struct{}
}

func newE2EFixture(t *testing.T) e2eFixture {
	t.Helper()
	return newE2EFixtureAt(t, func() time.Time { return time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC) })
}

// newE2EFixtureAt wires the fixture on the given clock. Flows that grant
// time-bound permissions need the real clock: effective permissions are
// resolved against wall time, so a grant minted on a frozen past clock is
// already expired.
func newE2EFixtureAt(t *testing.T, now func() time.Time) e2eFixture {
	t.Helper()
	return newE2EFixtureWith(t, now, false)
}

// newE2EFixtureWithCascade is newE2EFixtureAt plus the outbox forwarder, router
// and identity subscribers production runs: stamp-rotation events evict the
// stamp cache and membership deactivation revokes refresh families, so a rotated
// stamp answers 401 stale_token on the very next request.
func newE2EFixtureWithCascade(t *testing.T, now func() time.Time) e2eFixture {
	t.Helper()
	return newE2EFixtureWith(t, now, true)
}

func newE2EFixtureWith(t *testing.T, now func() time.Time, cascade bool) e2eFixture {
	t.Helper()
	return newE2EFixtureGrace(t, now, cascade, 0)
}

// newE2EFixtureGrace is newE2EFixtureWith plus the refresh grace window (zero is
// the strict rotation every other fixture runs).
func newE2EFixtureGrace(t *testing.T, now func() time.Time, cascade bool, grace time.Duration) e2eFixture {
	t.Helper()
	return newE2EFixtureIdle(t, now, cascade, grace, 0)
}

// newE2EFixtureIdle is newE2EFixtureGrace plus the idle lifetime (Refresh.SlidingTTL);
// zero leaves only the absolute lifetime (every older fixture's behaviour).
func newE2EFixtureIdle(t *testing.T, now func() time.Time, cascade bool, grace, idle time.Duration) e2eFixture {
	t.Helper()
	return newE2EFixtureCustom(t, now, cascade, grace, idle, nil)
}

// newE2EFixtureCustom is newE2EFixtureIdle plus a seam into the wired Identity module: wire (when
// non-nil) may replace handlers of the application before the server starts, for a test that
// needs an interleaving the HTTP surface cannot produce by itself.
func newE2EFixtureCustom(t *testing.T, now func() time.Time, cascade bool, grace, idle time.Duration, wire func(w *identityWiring, pool *pgxpool.Pool)) e2eFixture {
	t.Helper()
	return newE2EFixtureClocks(t, now, nil, cascade, grace, idle, wire)
}

// newE2EFixtureOnBusinessClock wires Identity, Orders, Home and Company settings on the one clock now, so a
// test about the business calendar (which month is current, which is past, the Home's day-25 prompt) reads every
// period from that clock and never from a literal month that the wall clock leaves behind.
//
// Floor: a test that adds a GST rate through the API (e2eRate, so invCreateProduct and the
// invoicedOrderID / packedOrderID chain built on it) needs now on or after 30 October 2026. Company
// settings runs on this clock too and those fixtures confirm their rates on "2026-10-30"; an earlier
// clock refuses them as `confirmed_on: in_future`. A test that seeds products directly (seedPricedProduct)
// has no floor.
func newE2EFixtureOnBusinessClock(t *testing.T, now func() time.Time) e2eFixture {
	t.Helper()
	return newE2EFixtureClocks(t, now, now, false, 0, 0, nil)
}

// newE2EFixtureClocks is the one fixture builder: now is Identity's (and Platform's and CRM's) clock;
// appsNow, when non-nil, is also Orders', Home's and Company settings' (nil leaves them on the wall clock,
// as every fixture before the business-clock one).
func newE2EFixtureClocks(t *testing.T, now, appsNow func() time.Time, cascade bool, grace, idle time.Duration, wire func(w *identityWiring, pool *pgxpool.Pool)) e2eFixture {
	t.Helper()
	homeNow := appsNow
	if homeNow == nil {
		homeNow = time.Now
	}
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
			SlidingTTL:  idle,
			GraceWindow: grace,
		},
		// The e2e worlds add dozens of members as one owner; the add-member budget per acting
		// person (re-review 2 OOS-C) is proven by TestE2E_CreateUser_TheBudgetIsTheActingPersons.
		RateLimit: config.RateLimitConfig{CreateUser: generousCreateUser},
	}
	hybrid := newTestHybridCache(t)
	wiring, err := wireIdentity(newHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	if wire != nil {
		wire(&wiring, pool)
	}
	if cascade {
		startStampCascade(t, pool, wiring)
	}
	// The request context names the client the way production does (httpmw.ClientKey
	// behind argonClientContext), with the loopback peer a trusted proxy: a request
	// is its own X-Forwarded-For client, or 127.0.0.1 without the header. A refresh
	// grace replay is bound to that client (fix round 13, item 3).
	trusted, err := httpmw.ParseTrustedProxies("127.0.0.0/8")
	if err != nil {
		t.Fatalf("trusted proxies: %v", err)
	}
	srv := httptest.NewServer(argonClientContext(trusted)(newServer(silentLogger(), wiring.App, wirePlatform(depsOf(pool, now)), wireInventory(depsOf(pool, nil)), wireCrm(depsOf(pool, now)), wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, appsNow)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, appsNow)), wiring.Issuer, wiring.StampValidator,
		withAudit(audit.NewWriter(pool, silentLogger(), time.Now), silentLogger(), otel.GetMeterProvider(), time.Now),
		withHome(wireHome(depsOf(pool, homeNow))),
		withPurchase(wirePurchase(depsOf(pool, time.Now))))))
	t.Cleanup(srv.Close)
	return e2eFixture{
		URL:     srv.URL,
		Issuer:  wiring.Issuer,
		Pool:    pool,
		app:     wiring.App,
		persons: wiring.Persons,
		stamps:  wiring.StampCache,
		janitor: wiring.Janitor,
	}
}

// evictStamp drops the person's cached security stamp so the next freshness
// check reads the stored (rotated) one. The fixtures without the cascade need it
// between a stamp-rotating change and a fresh login of the same person; the
// cascade fixture does it through the subscriber.
func (f e2eFixture) evictStamp(t *testing.T, personID string) {
	t.Helper()
	if err := f.stamps.Invalidate(t.Context(), person.ID(personID)); err != nil {
		t.Fatalf("evict stamp: %v", err)
	}
}

// registeredTenant captures the IDs + access token of a freshly-
// registered tenant + admin login. Convenience for cross-tenant
// scenarios that always need both registration + an authenticated
// caller.
type registeredTenant struct {
	TenantID     string
	PersonID     string
	MembershipID string
	Slug         string
	Email        string
	Password     string
	AccessToken  string
	RefreshToken string
}

// registerAndLogin registers a fresh tenant + immediately logs in as
// its admin. Slug + email are derived from a UUIDv7 suffix to ensure
// per-test uniqueness when running in parallel.
func (f e2eFixture) registerAndLogin(t *testing.T, namePrefix string) registeredTenant {
	t.Helper()
	reg := f.registerOnly(t, namePrefix)
	// The admin holds a temporary credential (flag set, enforced by the API); these
	// fixtures are about everything else, so clear it. The forced-change flow has
	// its own tests (must_change_password_e2e_test.go).
	identitytest.ClearMustChangePassword(t, f.Pool, reg.Email)
	login := f.loginPair(t, reg.Email, reg.Password)
	reg.AccessToken, reg.RefreshToken = login.AccessToken, login.RefreshToken
	return reg
}

// fixtureFakers is the generator per test, not per fixture: a helper that hand-builds a fixture
// (a struct literal, wiredFixture) still shares the test's run-unique token, so a value created
// earlier in the test stays findable by the token the test searches with, and a member's
// generated name carries the label the test looked for.
var fixtureFakers sync.Map // test name → *faketest.Faker

// gen returns this test's value generator (see internal/common/faketest).
func (f e2eFixture) gen(t *testing.T) *faketest.Faker {
	t.Helper()
	v, _ := fixtureFakers.LoadOrStore(t.Name(), faketest.New(t))
	return v.(*faketest.Faker)
}

// registerOnly registers a fresh tenant with its admin and does NOT log in: the
// admin still holds the temporary credential (must_change_password).
func (f e2eFixture) registerOnly(t *testing.T, namePrefix string) registeredTenant {
	t.Helper()
	gen := f.gen(t)
	slugStr := gen.Label(namePrefix)
	adminAddr := gen.Email(namePrefix + "-admin")
	password := gen.Password()

	// Tenant registration is operator-only over HTTP (ADR 0053/0068 D6);
	// fixtures onboard through the command, the same path cmd/bootstrap uses.
	slugVO, err := slug.New(slugStr)
	if err != nil {
		t.Fatalf("slug %s: %v", slugStr, err)
	}
	adminEmail, err := email.New(adminAddr)
	if err != nil {
		t.Fatalf("email %s: %v", adminAddr, err)
	}
	regOut, err := f.app.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: slugVO, LegalName: gen.Company() + " Pharma Pvt Ltd", DisplayName: namePrefix,
		AdminEmail: adminEmail, AdminPassword: password, AdminFirstName: gen.FirstName(), AdminLastName: gen.LastName(),
	})
	if err != nil {
		t.Fatalf("register %s: %v", namePrefix, err)
	}
	return registeredTenant{
		TenantID:     string(regOut.TenantID),
		PersonID:     string(regOut.PersonID),
		MembershipID: string(regOut.MembershipID),
		Slug:         slugStr,
		Email:        adminAddr,
		Password:     password,
	}
}

// mintPlatformToken issues a synthetic Platform-tier JWT for tests
// that need operator-level access. Operators are seeded operationally
// in production (no HTTP endpoint provisions them — see A.7
// "Deferred"); for testing we mint directly via the issuer.
//
// The operator is a real person signed in to a real company (see
// [mintOperatorJWTExact]): the JWT's `security_stamp` and `family_id` are that
// login's stamp and that session, so [authn.RequireFreshStamp] lets the request
// through. The freshness gate is not bypassable for synthetic operators.
//
// Pass operatorPersonID="" to auto-generate a UUIDv7. For tests that
// need a stable ID across calls (e.g. operator-isolation scenarios),
// pass an explicit ID; the helper still inserts a Person under that ID.
func (f e2eFixture) mintPlatformToken(t *testing.T, operatorPersonID string) string {
	t.Helper()
	return mintOperatorJWT(t, f, operatorPersonID, nil, false)
}

// mintPlatformTokenWith mints a platform-operator JWT that always carries
// platform.tenants.create plus the standard operator permissions and any
// extra permissions; superUser sets the is_super_user claim.
func (f e2eFixture) mintPlatformTokenWith(t *testing.T, perms []string, superUser bool) string {
	t.Helper()
	return mintOperatorJWT(t, f, "",
		append([]string{permission.IdentityPermissions.Platform.TenantsCreate}, perms...), superUser)
}

// wiredFixture is the fixture over a hand-built server's identity wiring, for tests that do not
// use newE2EFixture but mint operators too.
func wiredFixture(pool *pgxpool.Pool, w identityWiring) e2eFixture {
	return e2eFixture{Issuer: w.Issuer, Pool: pool, app: w.App, persons: w.Persons, stamps: w.StampCache}
}

// mintOperatorJWT is the shared body behind the fixture helpers.
func mintOperatorJWT(t *testing.T, f e2eFixture, operatorPersonID string, extra []string, superUser bool) string {
	t.Helper()
	return mintOperatorJWTExact(t, f, operatorPersonID, append([]string{
		permission.IdentityPermissions.Platform.TenantsView,
		permission.IdentityPermissions.Platform.TenantsManage,
		permission.IdentityPermissions.Platform.UsersView,
		permission.IdentityPermissions.Platform.UsersManage,
		permission.IdentityPermissions.Platform.ImpersonationManage,
	}, extra...), superUser)
}

// mintOperatorJWTExact mints a slug-anchored platform operator JWT carrying
// exactly perms (no implicit defaults).
//
// The operator Person is seeded under operatorPersonID and signed in to a company of
// their own, which stands for the platform tenant (the token carries the platform slug
// and is_platform): since ADR 0079's 2026-12-09 amendment a session is in a company and
// the freshness gate checks the stamp of the login there, so an operator with no company
// could hold no valid token.
func mintOperatorJWTExact(t *testing.T, f e2eFixture, operatorPersonID string, perms []string, superUser bool) string {
	t.Helper()
	return mintOperatorJWTSteppedUp(t, f, operatorPersonID, perms, superUser, time.Time{})
}

// mintOperatorJWTSteppedUp is [mintOperatorJWTExact] whose session last stepped up at stepUpAt (zero: never).
func mintOperatorJWTSteppedUp(t *testing.T, f e2eFixture, operatorPersonID string, perms []string, superUser bool, stepUpAt time.Time) string {
	t.Helper()
	if operatorPersonID == "" {
		operatorPersonID = ids.NewV7().String()
	}
	suffix := operatorPersonID[len(operatorPersonID)-12:]
	addr, err := email.New("operator-" + suffix + "@platform.test")
	if err != nil {
		t.Fatalf("operator email: %v", err)
	}
	op, err := person.New(person.ID(operatorPersonID), addr, "Platform", "Operator", testNow)
	if err != nil {
		t.Fatalf("operator person.New: %v", err)
	}
	if err := f.persons.Add(t.Context(), op); err != nil {
		t.Fatalf("operator persons.Add: %v", err)
	}
	sl, err := slug.New("operator-" + suffix)
	if err != nil {
		t.Fatalf("operator slug: %v", err)
	}
	reg, err := f.app.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: sl, LegalName: "Operator " + suffix + " Pvt Ltd", DisplayName: "Operator " + suffix,
		AdminEmail: addr, AdminPassword: "Correct-Horse-Battery-9!" + suffix, AdminFirstName: "Platform", AdminLastName: "Operator",
	})
	if err != nil {
		t.Fatalf("operator's company: %v", err)
	}
	session, stamp := identitytest.Session(t, f.Pool, operatorPersonID, reg.TenantID)

	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID:      operatorPersonID,
		TenantID:      reg.TenantID.String(),
		TenantSlug:    "platform",
		MembershipID:  reg.MembershipID.String(),
		SecurityStamp: stamp,
		FamilyID:      session,
		IsPlatform:    true,
		IsSuperUser:   superUser,
		Permissions:   perms,
		StepUpAt:      stepUpAt,
	})
	if err != nil {
		t.Fatalf("mint platform token: %v", err)
	}
	return tok
}

// ----- HTTP helpers ---------------------------------------------------------

func (f e2eFixture) postJSON(t *testing.T, path string, body any) httpResp {
	t.Helper()
	return f.do(t, http.MethodPost, path, "", body)
}

func (f e2eFixture) authedJSON(t *testing.T, method, path, token string, body any) httpResp {
	t.Helper()
	return f.do(t, method, path, token, body)
}

func (f e2eFixture) do(t *testing.T, method, path, token string, body any) httpResp {
	t.Helper()
	return f.doWithHeaders(t, method, path, token, body, nil)
}

// doWithHeaders is [e2eFixture.do] plus extra request headers (for example
// the ADR 0039 X-Tenant-Id operator scope header).
func (f e2eFixture) doWithHeaders(t *testing.T, method, path, token string, body any, headers map[string]string) httpResp {
	t.Helper()
	r, err := f.tryDo(t.Context(), method, path, token, body, headers)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return r
}

// overridesVersionNotShown is what a caller who was not shown a member's
// overrides (no permission, no rank over the member, another tenant) sends as the
// version: such a caller is refused before any version is compared.
const overridesVersionNotShown = "not-shown-to-this-caller"

// readOverridesVersion is the overrides_version GET /users/{id} hands the caller
// for the member a .../permission-overrides path names, or
// [overridesVersionNotShown] when the read shows the caller none.
func (f e2eFixture) readOverridesVersion(ctx context.Context, overridesPath, token string, headers map[string]string) string {
	r, err := f.tryDo(ctx, http.MethodGet, strings.TrimSuffix(overridesPath, "/permission-overrides"), token, nil, headers)
	if err != nil || r.status != http.StatusOK {
		return overridesVersionNotShown
	}
	var u ports.UserDto
	if err := json.Unmarshal(r.body, &u); err != nil || u.OverridesVersion == "" {
		return overridesVersionNotShown
	}
	return u.OverridesVersion
}

// overridesVersion is the version a caller who IS shown the member's overrides
// reads; it fails the test when the read shows none.
func (f e2eFixture) overridesVersion(t *testing.T, token, membershipID string) string {
	t.Helper()
	u := f.getUser(t, token, membershipID)
	if u.PermissionOverrides == nil || u.OverridesVersion == "" {
		t.Fatalf("GET /users/%s shows this caller no overrides_version (overrides %+v)", membershipID, u.PermissionOverrides)
	}
	return u.OverridesVersion
}

// rawBody is a request body sent byte for byte (malformed, duplicate-key and other
// hand-written JSON); every other body value is JSON-encoded.
type rawBody string

// tryDo is the request primitive behind [e2eFixture.doWithHeaders]. It returns the
// error instead of failing the test, so goroutines (race tests) can use it:
// t.Fatalf is only legal on the test's own goroutine.
func (f e2eFixture) tryDo(ctx context.Context, method, path, token string, body any, headers map[string]string) (httpResp, error) {
	// A save of permission overrides must carry the overrides_version of the read
	// it was made from. A typed body that names none is sent the way a client
	// sends it: read the user as the SAME caller (same token, same headers), then
	// save with the version that read returned. A test that means to send a
	// particular version (a stale one, none at all) sets the field or sends a map
	// or a rawBody, which are never touched.
	if req, ok := body.(ports.ReplaceUserPermissionOverridesRequest); ok && req.OverridesVersion == "" && method == http.MethodPatch {
		req.OverridesVersion = f.readOverridesVersion(ctx, path, token, headers)
		body = req
	}
	var buf io.Reader
	switch b := body.(type) {
	case nil:
	case rawBody:
		buf = strings.NewReader(string(b))
	default:
		enc := &bytes.Buffer{}
		if err := json.NewEncoder(enc).Encode(body); err != nil {
			return httpResp{}, fmt.Errorf("encode body: %w", err)
		}
		buf = enc
	}
	if f.abort != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		go func() {
			select {
			case <-f.abort:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	req, err := http.NewRequestWithContext(ctx, method, f.URL+path, buf)
	if err != nil {
		return httpResp{}, fmt.Errorf("new request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// The web's server sends the reason an operator gave with every scoped call (ADR 0076 P3); a
	// test that means to omit it, or send a bad one, names the header itself (an empty value too).
	// The same goes for an operator's call through a /tenants/{tenantId}/... URL (review G4 I-1).
	_, scoped := headers["X-Tenant-Id"]
	if scoped || strings.HasPrefix(path, "/api/v1/tenants/") {
		if _, named := headers["X-Tenant-Scope-Reason"]; !named {
			req.Header.Set("X-Tenant-Scope-Reason", "e2e support ticket")
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return httpResp{}, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return httpResp{}, fmt.Errorf("read body: %w", err)
	}
	return httpResp{status: resp.StatusCode, body: respBody, header: resp.Header}, nil
}

func decodeError(t *testing.T, body []byte) ports.ErrorResponse {
	t.Helper()
	var er ports.ErrorResponse
	if err := json.Unmarshal(body, &er); err != nil {
		t.Fatalf("decode error: %v body=%s", err, body)
	}
	return er
}

// ----- Cross-tenant negatives (RLS + ownership gates) -----------------------

// TestE2E_CrossTenant_TenantRouteRejectedAsForbidden — Tenant A admin
// hitting /api/v1/tenants/{tenantBId}/profile. The
// path-tenant gate (RequireTenantPermission) short-circuits at 403 BEFORE the
// repository sees the request — the JWT tenant_id claim doesn't
// match the URL path tenant.
func TestE2E_CrossTenant_TenantRouteRejectedAsForbidden(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")

	// Read attempt: A trying to read B → 403.
	read := f.authedJSON(t, http.MethodGet,
		"/api/v1/tenants/"+tenantB.TenantID, tenantA.AccessToken, nil)
	if read.status != http.StatusForbidden {
		t.Errorf("GET cross-tenant: status %d, want 403; body=%s", read.status, read.body)
	}
	// Write attempt: A trying to rename B → 403.
	write := f.authedJSON(t, http.MethodPatch,
		"/api/v1/tenants/"+tenantB.TenantID+"/profile",
		tenantA.AccessToken,
		ports.UpdateTenantProfileRequest{LegalName: "hijacked", DisplayName: "h"})
	if write.status != http.StatusForbidden {
		t.Errorf("PATCH cross-tenant: status %d, want 403; body=%s", write.status, write.body)
	}
}

// TestE2E_CrossTenant_UserRouteHiddenAsNotFound — Tenant A admin
// hitting /api/v1/users/{tenantBMembershipId}. Per security.md
// enumeration-safety: cross-tenant access collapses to 404 (RLS
// silently filters at the DB level; the handler can't distinguish
// "wrong tenant" from "doesn't exist").
func TestE2E_CrossTenant_UserRouteHiddenAsNotFound(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")

	read := f.authedJSON(t, http.MethodGet,
		"/api/v1/users/"+tenantB.MembershipID, tenantA.AccessToken, nil)
	if read.status != http.StatusNotFound {
		t.Errorf("GET cross-tenant user: status %d, want 404; body=%s", read.status, read.body)
	}
	if er := decodeError(t, read.body); er.Error != ports.ErrCodeUserNotFound {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeUserNotFound)
	}

	patch := f.authedJSON(t, http.MethodPatch,
		"/api/v1/users/"+tenantB.MembershipID+"/profile",
		tenantA.AccessToken,
		ports.UpdateUserProfileRequest{Designation: "hijacked"})
	if patch.status != http.StatusNotFound {
		t.Errorf("PATCH cross-tenant user: status %d, want 404; body=%s", patch.status, patch.body)
	}

	deact := f.authedJSON(t, http.MethodPost,
		"/api/v1/users/"+tenantB.MembershipID+"/departures",
		tenantA.AccessToken,
		ports.MarkUserLeftRequest{Reason: "cross-tenant attack"})
	if deact.status != http.StatusNotFound {
		t.Errorf("POST cross-tenant deactivate: status %d, want 404; body=%s", deact.status, deact.body)
	}

	// And confirm Tenant A's listing returns ONLY its own users
	// (not Tenant B's). This is the affirmative side of RLS — proves
	// LIST queries are correctly scoped.
	list := f.authedJSON(t, http.MethodGet, "/api/v1/users", tenantA.AccessToken, nil)
	if list.status != http.StatusOK {
		t.Fatalf("list users: status %d body %s", list.status, list.body)
	}
	var lr ports.ListUsersResponse
	if err := json.Unmarshal(list.body, &lr); err != nil {
		t.Fatalf("list decode: %v", err)
	}
	if len(lr.Users) != 1 {
		t.Errorf("len(users) = %d, want 1 (only Tenant A's admin)", len(lr.Users))
	}
	for _, u := range lr.Users {
		if u.TenantID == tenantB.TenantID {
			t.Errorf("Tenant A's listing leaked Tenant B membership: %+v", u)
		}
	}
}

// TestE2E_CrossTenant_RoleRouteHiddenAsNotFound — Tenant A trying to
// read or mutate Tenant B's roles. Same RLS-collapse-to-404 rule.
func TestE2E_CrossTenant_RoleRouteHiddenAsNotFound(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")

	// Tenant B creates a custom role.
	createInB := f.roleWrite(t, http.MethodPost, "/api/v1/roles", tenantB.AccessToken,
		ports.CreateRoleRequest{Name: "B Custom Role", HierarchyLevel: 50})
	if createInB.status != http.StatusCreated {
		t.Fatalf("create role in B: status %d body %s", createInB.status, createInB.body)
	}
	var bRole ports.RoleDto
	if err := json.Unmarshal(createInB.body, &bRole); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Tenant A tries to read it → 404.
	read := f.authedJSON(t, http.MethodGet,
		"/api/v1/roles/"+bRole.ID, tenantA.AccessToken, nil)
	if read.status != http.StatusNotFound {
		t.Errorf("GET cross-tenant role: status %d, want 404; body=%s", read.status, read.body)
	}

	// Tenant A's own caller cannot write any role (LeadKart platform authority, ADR 0073 addendum): the
	// route gate answers 403 before the role is looked up, so there is nothing to hide.
	for _, verb := range []string{"deactivate", "reactivate"} {
		res := f.doWithHeaders(t, http.MethodPost, "/api/v1/roles/"+bRole.ID+"/"+verb, tenantA.AccessToken, nil, asCompanyHdr)
		if res.status != http.StatusForbidden {
			t.Errorf("company POST %s cross-tenant role: status %d, want 403 (the gate); body=%s", verb, res.status, res.body)
		}
	}
	// The platform operator scoped to tenant A reaches A's roles only: B's role is a 404 (a role is
	// never deleted, ADR 0073).
	for _, verb := range []string{"deactivate", "reactivate"} {
		res := f.roleWrite(t, http.MethodPost, "/api/v1/roles/"+bRole.ID+"/"+verb, tenantA.AccessToken, nil)
		if res.status != http.StatusNotFound {
			t.Errorf("operator scoped to A: POST %s on B's role: status %d, want 404; body=%s", verb, res.status, res.body)
		}
	}

	// Tenant A's listing must NOT include B's custom role. (System
	// defaults seeded per-tenant are local to A's tenant — those
	// rows are different identities even if they share a name.)
	list := f.authedJSON(t, http.MethodGet, "/api/v1/roles", tenantA.AccessToken, nil)
	if list.status != http.StatusOK {
		t.Fatalf("list roles in A: status %d body %s", list.status, list.body)
	}
	var lr ports.ListRolesResponse
	if err := json.Unmarshal(list.body, &lr); err != nil {
		t.Fatalf("list decode: %v", err)
	}
	for _, r := range lr.Roles {
		if r.ID == bRole.ID {
			t.Errorf("Tenant A's listing leaked Tenant B role %s", r.ID)
		}
	}
}

// TestE2E_CrossTenant_SessionRevokeBlocked — DELETE
// /api/v1/auth/sessions/{familyId} for a session owned by another
// Person. Per security.md enumeration-safety: cross-Person revocation
// collapses to 404 (NOT 403 — defeats family-id enumeration via
// ownership probing).
func TestE2E_CrossTenant_SessionRevokeBlocked(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")

	// Tenant A's admin lists their sessions.
	listA := f.authedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tenantA.AccessToken, nil)
	if listA.status != http.StatusOK {
		t.Fatalf("list sessions A: status %d body %s", listA.status, listA.body)
	}
	var sessA ports.ListSessionsResponse
	if err := json.Unmarshal(listA.body, &sessA); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(sessA.Sessions) != 1 {
		t.Fatalf("expected 1 session for A, got %d", len(sessA.Sessions))
	}
	aFamilyID := sessA.Sessions[0].FamilyID

	// Tenant B tries to revoke Tenant A's family → 404 (ownership gate).
	revoke := f.authedJSON(t, http.MethodDelete,
		"/api/v1/auth/sessions/"+aFamilyID, tenantB.AccessToken, nil)
	if revoke.status != http.StatusNotFound {
		t.Errorf("cross-Person revoke: status %d, want 404; body=%s", revoke.status, revoke.body)
	}

	// Tenant A's family must STILL be active (B's attempt was a no-op).
	listAAgain := f.authedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tenantA.AccessToken, nil)
	var sessA2 ports.ListSessionsResponse
	_ = json.Unmarshal(listAAgain.body, &sessA2) // arch-test:ignore-err — best-effort decode; len assertion below catches body shape failures
	if len(sessA2.Sessions) != 1 {
		t.Errorf("Tenant A's session count after attack = %d, want 1", len(sessA2.Sessions))
	}
}

// ----- Platform-tier negatives (tenant Admin reaching operator routes) ------

// TestE2E_PlatformGate_TenantAdminBlocked — every /api/v1/platform/...
// route MUST return 403 to a tenant-Admin token. Sweeps the most
// important platform endpoints in one test for breadth.
func TestE2E_PlatformGate_TenantAdminBlocked(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"ListAllTenants", http.MethodGet, "/api/v1/platform/tenants", nil},
		{"GetPerson", http.MethodGet, "/api/v1/platform/persons/" + tenantA.PersonID, nil},
		{"ListPersonMemberships", http.MethodGet,
			"/api/v1/platform/persons/" + tenantA.PersonID + "/memberships", nil},
		{"GlobalSuspendPerson", http.MethodPost,
			"/api/v1/platform/persons/" + tenantA.PersonID + "/global-suspend",
			ports.GlobalSuspendPersonRequest{Reason: "this is a 10+ char reason"}},
		{"SuspendTenant", http.MethodPost,
			"/api/v1/tenants/" + tenantA.TenantID + "/suspend",
			ports.SuspendTenantRequest{Reason: "this is a 10+ char reason"}},
		{"PlatformStats", http.MethodGet, "/api/v1/platform/stats", nil},
		{"CreateImpersonationSession", http.MethodPost,
			"/api/v1/platform/impersonation/sessions",
			ports.CreateImpersonationSessionRequest{
				TargetTenantID: tenantA.TenantID,
				Reason:         "diagnostic: cross-tenant audit work",
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resp := f.authedJSON(t, c.method, c.path, tenantA.AccessToken, c.body)
			if resp.status != http.StatusForbidden {
				t.Errorf("%s %s: status %d, want 403; body=%s",
					c.method, c.path, resp.status, resp.body)
			}
		})
	}
}

// TestE2E_Auth_NoToken_Returns401 — authenticated routes without a
// Bearer token return 401, not 404 or 200.
func TestE2E_Auth_NoToken_Returns401(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	cases := []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v1/users"},
		{http.MethodGet, "/api/v1/roles"},
		{http.MethodGet, "/api/v1/auth/sessions"},
		{http.MethodGet, "/api/v1/platform/tenants"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			t.Parallel()
			resp := f.authedJSON(t, c.method, c.path, "", nil)
			if resp.status != http.StatusUnauthorized {
				t.Errorf("status: got %d, want 401; body=%s", resp.status, resp.body)
			}
		})
	}
}

// ----- Platform happy paths -------------------------------------------------

// TestE2E_PlatformOperator_BypassesTenantGate — a Platform-tier token
// can read/mutate any tenant's resources via /api/v1/tenants/{id}/...
// routes. This is the "is_platform=true" bypass the
// path-tenant gate (RequireTenantPermission) honours.
func TestE2E_PlatformOperator_BypassesTenantGate(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	// Lifecycle routes name their own permissions (identity.tenants.suspend /
	// activate): platform-tenant membership alone no longer opens them.
	platformTok := f.mintPlatformTokenWith(t, []string{
		permission.IdentityPermissions.Tenants.Suspend, permission.IdentityPermissions.Tenants.Activate,
	}, false)

	// Read any tenant.
	read := f.authedJSON(t, http.MethodGet,
		"/api/v1/tenants/"+tenantA.TenantID, platformTok, nil)
	if read.status != http.StatusOK {
		t.Errorf("Platform GET tenant: status %d, want 200; body=%s", read.status, read.body)
	}

	// Suspend any tenant (Platform-only route).
	suspend := f.authedJSON(t, http.MethodPost,
		"/api/v1/tenants/"+tenantA.TenantID+"/suspend",
		platformTok,
		ports.SuspendTenantRequest{Reason: "compliance hold 2026-05-07"})
	if suspend.status != http.StatusOK {
		t.Errorf("Platform suspend: status %d, want 200; body=%s", suspend.status, suspend.body)
	}

	// Activate again — round-trip lifecycle.
	activate := f.authedJSON(t, http.MethodPost,
		"/api/v1/tenants/"+tenantA.TenantID+"/activate",
		platformTok, nil)
	if activate.status != http.StatusOK {
		t.Errorf("Platform activate: status %d, want 200; body=%s", activate.status, activate.body)
	}
}

// TestE2E_PlatformOperator_ListsAllTenants — operator's
// /api/v1/platform/tenants returns BOTH tenants (cross-tenant view).
func TestE2E_PlatformOperator_ListsAllTenants(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")
	platformTok := f.mintPlatformToken(t, "")

	resp := f.authedJSON(t, http.MethodGet, "/api/v1/platform/tenants", platformTok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("list all tenants: status %d body %s", resp.status, resp.body)
	}
	var lr ports.ListAllTenantsResponse
	if err := json.Unmarshal(resp.body, &lr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	seenA, seenB := false, false
	for _, t := range lr.Tenants {
		if t.ID == tenantA.TenantID {
			seenA = true
		}
		if t.ID == tenantB.TenantID {
			seenB = true
		}
	}
	if !seenA || !seenB {
		t.Errorf("ListAllTenants missing one of the registered tenants: seenA=%v seenB=%v", seenA, seenB)
	}
}

// TestE2E_PlatformStats_ReflectsState — counts match the registered
// tenants + memberships.
//
// Per-helper contribution to the stats counters (encoded as a contract
// the helpers + assertions share, not magic numbers in the test body):
//
//	registerAndLogin → +1 tenant, +1 person, +1 active membership
//	mintPlatformToken → +1 person (the synthetic operator Person);
//	                    no tenant, no membership (TenantID claim is
//	                    synthetic, no DB row)
func TestE2E_PlatformStats_ReflectsState(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	admins := []registeredTenant{
		f.registerAndLogin(t, "acme"),
		f.registerAndLogin(t, "globex"),
	}
	operators := []string{f.mintPlatformToken(t, "")}

	// Each minted operator is a real person who is the admin of a company of their own
	// (mintOperatorJWTExact: a session needs a family and a login, ADR 0079 amendment).
	wantTenants := len(admins) + len(operators)
	wantPersons := len(admins) + len(operators)
	wantActiveMemberships := len(admins) + len(operators)

	resp := f.authedJSON(t, http.MethodGet, "/api/v1/platform/stats", operators[0], nil)
	if resp.status != http.StatusOK {
		t.Fatalf("stats: status %d body %s", resp.status, resp.body)
	}
	var stats ports.PlatformStatsResponse
	if err := json.Unmarshal(resp.body, &stats); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if stats.TenantsTotal != wantTenants {
		t.Errorf("TenantsTotal = %d, want %d (registerAndLogin × %d + mintPlatformToken × %d)",
			stats.TenantsTotal, wantTenants, len(admins), len(operators))
	}
	if stats.PersonsTotal != wantPersons {
		t.Errorf("PersonsTotal = %d, want %d (registerAndLogin × %d + mintPlatformToken × %d)",
			stats.PersonsTotal, wantPersons, len(admins), len(operators))
	}
	if stats.MembershipsActive != wantActiveMemberships {
		t.Errorf("MembershipsActive = %d, want %d (registerAndLogin × %d + mintPlatformToken × %d)",
			stats.MembershipsActive, wantActiveMemberships, len(admins), len(operators))
	}
}

// ----- Registering with an email Active elsewhere ------------------------------

// TestE2E_RegisterTenant_OwnerActiveElsewhereGetsALoginThere — registering a SECOND tenant
// with an admin email that already has an Active membership makes that person its owner with a
// login of the new company's (ADR 0079 amendment, 2026-12-09): the typed admin password signs in
// to the new company alone (to be changed), and the person's own password still to acme alone.
func TestE2E_RegisterTenant_OwnerActiveElsewhereGetsALoginThere(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	suffix := ids.NewV7().String()[len(ids.NewV7().String())-8:]
	typed := "Different-Password-Still-9!"
	resp := f.authedJSON(t, http.MethodPost, "/api/v1/tenants", f.mintPlatformTokenWith(t, nil, true), ports.RegisterTenantRequest{
		Slug:           "globex-" + suffix,
		LegalName:      "Globex Pharma Pvt Ltd",
		DisplayName:    "Globex",
		AdminEmail:     tenantA.Email, // Active in acme
		AdminPassword:  typed,
		AdminFirstName: "Globex",
		AdminLastName:  "Admin",
	})
	f.wantStatus(t, "register a company for an owner Active elsewhere", resp, http.StatusCreated)
	got := decodeInto[ports.RegisterTenantResponse](t, resp.body)
	if got.PersonID != tenantA.PersonID {
		t.Fatalf("registration: person %s, want acme's owner %s", got.PersonID, tenantA.PersonID)
	}
	if inGlobex := f.rawLogin(t, tenantA.Email, typed); tenantOfToken(t, inGlobex.AccessToken) != got.TenantID || !inGlobex.MustChangePassword {
		t.Fatalf("the typed admin password signed in to %s (must change %v), want globex %s and a forced change",
			tenantOfToken(t, inGlobex.AccessToken), inGlobex.MustChangePassword, got.TenantID)
	}
	if inAcme := f.rawLogin(t, tenantA.Email, tenantA.Password); tenantOfToken(t, inAcme.AccessToken) != tenantA.TenantID {
		t.Fatalf("the owner's own password signed in to %s, want acme %s", tenantOfToken(t, inAcme.AccessToken), tenantA.TenantID)
	}
}

// ----- Self-service positives (sanity that authentic happy paths work) ------

// TestE2E_TenantAdmin_SelfServicePath — Admin reads + updates own
// tenant + own memberships + lists own roles. Affirmative path that
// proves the new endpoints work end-to-end through real DB +
// adapter, not just unit-test fakes.
func TestE2E_TenantAdmin_SelfServicePath(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	// GET own tenant.
	read := f.authedJSON(t, http.MethodGet,
		"/api/v1/tenants/"+tenantA.TenantID, tenantA.AccessToken, nil)
	if read.status != http.StatusOK {
		t.Fatalf("GET own tenant: %d body %s", read.status, read.body)
	}

	// PATCH profile.
	patch := f.authedJSON(t, http.MethodPatch,
		"/api/v1/tenants/"+tenantA.TenantID+"/profile",
		tenantA.AccessToken,
		ports.UpdateTenantProfileRequest{
			LegalName: "Acme Renamed Pvt Ltd", DisplayName: "Acme R",
		})
	if patch.status != http.StatusOK {
		t.Errorf("PATCH profile: %d body %s", patch.status, patch.body)
	}

	// GET own membership.
	getU := f.authedJSON(t, http.MethodGet,
		"/api/v1/users/"+tenantA.MembershipID, tenantA.AccessToken, nil)
	if getU.status != http.StatusOK {
		t.Errorf("GET own membership: %d body %s", getU.status, getU.body)
	}

	// PATCH own profile.
	patchU := f.authedJSON(t, http.MethodPatch,
		"/api/v1/users/"+tenantA.MembershipID+"/profile",
		tenantA.AccessToken,
		ports.UpdateUserProfileRequest{
			Designation: "Founder", Department: "Executive",
		})
	if patchU.status != http.StatusOK {
		t.Errorf("PATCH own profile: %d body %s", patchU.status, patchU.body)
	}

	// GET roles list.
	roles := f.authedJSON(t, http.MethodGet, "/api/v1/roles", tenantA.AccessToken, nil)
	if roles.status != http.StatusOK {
		t.Errorf("GET roles: %d body %s", roles.status, roles.body)
	}
}

// ----- Impersonation lifecycle ----------------------------------------------

// TestE2E_Impersonation_Lifecycle — create + list + end. Single
// operator, single session.
func TestE2E_Impersonation_Lifecycle(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	platformTok := f.mintPlatformToken(t, "")

	create := f.authedJSON(t, http.MethodPost,
		"/api/v1/platform/impersonation/sessions",
		platformTok,
		ports.CreateImpersonationSessionRequest{
			TargetTenantID:  tenantA.TenantID,
			Reason:          "diagnostic: investigating ticket TICKET-1234",
			DurationMinutes: 30,
		})
	if create.status != http.StatusCreated {
		t.Fatalf("create: %d body %s", create.status, create.body)
	}
	var cr ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(create.body, &cr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cr.SessionID == "" {
		t.Fatal("empty session id")
	}

	// List — must include this session.
	list := f.authedJSON(t, http.MethodGet,
		"/api/v1/platform/impersonation/sessions", platformTok, nil)
	if list.status != http.StatusOK {
		t.Fatalf("list: %d body %s", list.status, list.body)
	}
	var lr ports.ListImpersonationSessionsResponse
	if err := json.Unmarshal(list.body, &lr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	found := false
	for _, s := range lr.Sessions {
		if s.SessionID == cr.SessionID {
			found = true
			if s.TargetTenantID != tenantA.TenantID {
				t.Errorf("TargetTenantID = %q, want %q", s.TargetTenantID, tenantA.TenantID)
			}
		}
	}
	if !found {
		t.Errorf("session %s not in list", cr.SessionID)
	}

	// End.
	end := f.authedJSON(t, http.MethodDelete,
		"/api/v1/platform/impersonation/sessions/"+cr.SessionID, platformTok, nil)
	if end.status != http.StatusNoContent {
		t.Errorf("end: %d body %s", end.status, end.body)
	}

	// Listing again — empty.
	list2 := f.authedJSON(t, http.MethodGet,
		"/api/v1/platform/impersonation/sessions", platformTok, nil)
	var lr2 ports.ListImpersonationSessionsResponse
	_ = json.Unmarshal(list2.body, &lr2) // arch-test:ignore-err — best-effort decode; loop below tolerates empty slice
	for _, s := range lr2.Sessions {
		if s.SessionID == cr.SessionID {
			t.Error("ended session still appears in list")
		}
	}
}

// TestE2E_Impersonation_RejectsShortReason — reason < 10 chars
// must fail at 422 impersonation_invalid per the session VO's
// audit gate.
func TestE2E_Impersonation_RejectsShortReason(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	platformTok := f.mintPlatformToken(t, "")

	resp := f.authedJSON(t, http.MethodPost,
		"/api/v1/platform/impersonation/sessions",
		platformTok,
		ports.CreateImpersonationSessionRequest{
			TargetTenantID: tenantA.TenantID,
			Reason:         "short",
		})
	if resp.status != http.StatusUnprocessableEntity {
		t.Errorf("status: got %d, want 422; body=%s", resp.status, resp.body)
	}
	er := decodeError(t, resp.body)
	if er.Error != ports.ErrCodeImpersonationInvalid {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeImpersonationInvalid)
	}
}

// TestE2E_Impersonation_OperatorIsolation — operator A creates a
// session; operator B lists their own → does NOT see A's session.
func TestE2E_Impersonation_OperatorIsolation(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	operatorA := f.mintPlatformToken(t, ids.NewV7().String())
	operatorB := f.mintPlatformToken(t, ids.NewV7().String())

	// A creates a session.
	create := f.authedJSON(t, http.MethodPost,
		"/api/v1/platform/impersonation/sessions",
		operatorA,
		ports.CreateImpersonationSessionRequest{
			TargetTenantID: tenantA.TenantID,
			Reason:         "diagnostic: legitimate work session",
		})
	if create.status != http.StatusCreated {
		t.Fatalf("create: %d body %s", create.status, create.body)
	}
	var cr ports.CreateImpersonationSessionResponse
	_ = json.Unmarshal(create.body, &cr) // arch-test:ignore-err — best-effort decode; create.status checked above

	// B lists their sessions — must not see A's.
	list := f.authedJSON(t, http.MethodGet,
		"/api/v1/platform/impersonation/sessions", operatorB, nil)
	if list.status != http.StatusOK {
		t.Fatalf("list: %d body %s", list.status, list.body)
	}
	var lr ports.ListImpersonationSessionsResponse
	_ = json.Unmarshal(list.body, &lr) // arch-test:ignore-err — best-effort decode; list.status checked above
	for _, s := range lr.Sessions {
		if s.SessionID == cr.SessionID {
			t.Errorf("operator B saw operator A's session %s", s.SessionID)
		}
	}
}

// ----- Auth flow negatives --------------------------------------------------

// TestE2E_ChangePassword_RejectsWrongCurrent — authenticated, but
// supplies wrong current password → 401 incorrect_current_password.
func TestE2E_ChangePassword_RejectsWrongCurrent(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	resp := f.authedJSON(t, http.MethodPost,
		"/api/v1/auth/change-password", tenantA.AccessToken,
		ports.ChangePasswordRequest{
			CurrentPassword: "totally-wrong-password",
			NewPassword:     "Tr0ub4dor&3-newly-strong",
		})
	if resp.status != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401; body=%s", resp.status, resp.body)
	}
	er := decodeError(t, resp.body)
	if er.Error != ports.ErrCodeIncorrectCurrentPassword {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeIncorrectCurrentPassword)
	}
}

// TestE2E_EmailLinkRoutesAreGone — ADR 0078: no emailed-link flow is served any
// more (a forgotten password is an admin reset, an email change an approved
// request); the four routes are unknown.
func TestE2E_EmailLinkRoutesAreGone(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	for _, path := range []string{
		"/api/v1/auth/request-password-reset",
		"/api/v1/auth/reset-password",
		"/api/v1/auth/request-email-change",
		"/api/v1/auth/confirm-email-change",
	} {
		resp := f.postJSON(t, path, map[string]string{"email": "someone@nowhere.test", "token": "x", "new_password": "x", "new_email": "x@nowhere.test"})
		if resp.status != http.StatusNotFound {
			t.Errorf("POST %s: status %d, want 404; body=%s", path, resp.status, resp.body)
		}
	}
}

// The session's access token is a bearer secret: the stored answer of the command keeps the
// session id alone (ADR 0068).
func TestE2E_Impersonation_AccessTokenIsNeverStored(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil)
	tenantA := f.registerAndLogin(t, "acme")
	platformTok := f.mintPlatformToken(t, "")
	commandID := ids.NewV7().String()
	send := func() httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", platformTok,
			ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: "diagnostic: ticket TICKET-1234", DurationMinutes: 30},
			map[string]string{"X-Command-Id": commandID})
	}

	first := send()
	if first.status != http.StatusCreated {
		t.Fatalf("create: %d body %s", first.status, first.body)
	}
	var created ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(first.body, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	replay := send()

	if want := `{"session_id":"` + created.SessionID + `"}`; replay.status != http.StatusCreated || string(replay.body) != want {
		t.Errorf("replay: %d %s, want 201 %s", replay.status, replay.body, want)
	}
	// and what is stored, not only what is replayed, holds no token
	stored := f.storedAnswer(t, "/api/v1/platform/impersonation/sessions", platformTok, commandID,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: "diagnostic: ticket TICKET-1234", DurationMinutes: 30})
	if strings.Contains(string(stored.ResponseBody), created.AccessToken) || string(stored.ResponseBody) != `{"session_id":"`+created.SessionID+`"}` {
		t.Errorf("stored answer = %s, want the session id alone", stored.ResponseBody)
	}
}
