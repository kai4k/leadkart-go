//go:build integration

package hosttest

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
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/exportfiles"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var TestNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// httpFixture wires the full HTTP surface against a fresh testcontainers
// Postgres. Returned helpers:
//   - URL: httptest.Server URL.
//   - Issuer: minting platform-operator JWTs directly (no PlatformOnboarding
//     endpoint exists — operators are seeded operationally).
//   - Pool: for DB-level assertions when needed.
type HTTPFixture struct {
	URL     string
	Issuer  *jwt.Issuer
	Pool    *pgxpool.Pool
	App     app.Application
	Persons *adapters.PersonRepository
	// stamps is the stamp cache the route freshness gate reads; tests that rotate a
	// person's stamp and then log the person in again evict it (evictStamp), as the
	// production stamp-rotation subscriber does.
	Stamps *adapters.SecurityStampCache
	// janitor writes the impersonation ends the process notices itself; a test runs a tick of it (review
	// AUD N2-4: no request path writes them).
	Janitor *host.ImpersonationJanitor
	// abort, when set, cancels every request of the fixture once closed, and each request carries a
	// timeout: a rig that bounds its steps (import_conformance_integration_test.go) sets it.
	abort <-chan struct{}
}

func NewHTTPFixture(t *testing.T) HTTPFixture {
	t.Helper()
	return NewHTTPFixtureAt(t, func() time.Time { return time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC) })
}

// newHTTPFixtureAt wires the fixture on the given clock. Flows that grant
// time-bound permissions need the real clock: effective permissions are
// resolved against wall time, so a grant minted on a frozen past clock is
// already expired.
func NewHTTPFixtureAt(t *testing.T, now func() time.Time) HTTPFixture {
	t.Helper()
	return newHTTPFixtureWith(t, now, false)
}

// newHTTPFixtureWithCascade is newHTTPFixtureAt plus the outbox forwarder, router
// and identity subscribers production runs: stamp-rotation events evict the
// stamp cache and membership deactivation revokes refresh families, so a rotated
// stamp answers 401 stale_token on the very next request.
func NewHTTPFixtureWithCascade(t *testing.T, now func() time.Time) HTTPFixture {
	t.Helper()
	return newHTTPFixtureWith(t, now, true)
}

func newHTTPFixtureWith(t *testing.T, now func() time.Time, cascade bool) HTTPFixture {
	t.Helper()
	return NewHTTPFixtureGrace(t, now, cascade, 0)
}

// newHTTPFixtureGrace is newHTTPFixtureWith plus the refresh grace window (zero is
// the strict rotation every other fixture runs).
func NewHTTPFixtureGrace(t *testing.T, now func() time.Time, cascade bool, grace time.Duration) HTTPFixture {
	t.Helper()
	return NewHTTPFixtureIdle(t, now, cascade, grace, 0)
}

// newHTTPFixtureIdle is newHTTPFixtureGrace plus the idle lifetime (Refresh.SlidingTTL);
// zero leaves only the absolute lifetime (every older fixture's behaviour).
func NewHTTPFixtureIdle(t *testing.T, now func() time.Time, cascade bool, grace, idle time.Duration) HTTPFixture {
	t.Helper()
	return NewHTTPFixtureCustom(t, now, cascade, grace, idle, nil)
}

// newHTTPFixtureCustom is newHTTPFixtureIdle plus a seam into the wired Identity module: wire (when
// non-nil) may replace handlers of the application before the server starts, for a test that
// needs an interleaving the HTTP surface cannot produce by itself.
func NewHTTPFixtureCustom(t *testing.T, now func() time.Time, cascade bool, grace, idle time.Duration, wire func(w *host.IdentityWiring, pool *pgxpool.Pool)) HTTPFixture {
	t.Helper()
	return NewHTTPFixtureClocks(t, now, nil, cascade, grace, idle, wire)
}

// newHTTPFixtureOnBusinessClock wires Identity, Orders, Home and Company settings on the one clock now, so a
// test about the business calendar (which month is current, which is past, the Home's day-25 prompt) reads every
// period from that clock and never from a literal month that the wall clock leaves behind.
//
// Floor: a test that adds a GST rate through the API (httpRate, so invCreateProduct and the
// invoicedOrderID / packedOrderID chain built on it) needs now on or after 30 October 2026. Company
// settings runs on this clock too and those fixtures confirm their rates on "2026-10-30"; an earlier
// clock refuses them as `confirmed_on: in_future`. A test that seeds products directly (seedPricedProduct)
// has no floor.
func NewHTTPFixtureOnBusinessClock(t *testing.T, now func() time.Time) HTTPFixture {
	t.Helper()
	return NewHTTPFixtureClocks(t, now, now, false, 0, 0, nil)
}

// newHTTPFixtureClocks is the one fixture builder: now is Identity's (and Platform's and CRM's) clock;
// appsNow, when non-nil, is also Orders', Home's and Company settings' (nil leaves them on the wall clock,
// as every fixture before the business-clock one).
func NewHTTPFixtureClocks(t *testing.T, now, appsNow func() time.Time, cascade bool, grace, idle time.Duration, wire func(w *host.IdentityWiring, pool *pgxpool.Pool)) HTTPFixture {
	t.Helper()
	homeNow := appsNow
	if homeNow == nil {
		homeNow = time.Now
	}
	pool := StartWiredPostgresForHTTP(t)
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
		// The http worlds add dozens of members as one owner; the add-member budget per acting
		// person (re-review 2 OOS-C) is proven by TestHTTP_CreateUser_TheBudgetIsTheActingPersons.
		RateLimit: config.RateLimitConfig{CreateUser: GenerousCreateUser},
	}
	hybrid := NewTestHybridCache(t)
	wiring, err := host.WireIdentity(host.NewDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	if wire != nil {
		wire(&wiring, pool)
	}
	if cascade {
		StartStampCascade(t, pool, wiring)
	}
	// The request context names the client the way production does (httpmw.ClientKey
	// behind argonClientContext), with the loopback peer a trusted proxy: a request
	// is its own X-Forwarded-For client, or 127.0.0.1 without the header. A refresh
	// grace replay is bound to that client (fix round 13, item 3).
	trusted, err := httpmw.ParseTrustedProxies("127.0.0.0/8")
	if err != nil {
		t.Fatalf("trusted proxies: %v", err)
	}
	purchase := host.WirePurchase(DepsOf(pool, time.Now))
	srv := httptest.NewServer(host.ArgonClientContext(trusted)(host.NewServer(SilentLogger(), wiring.App, host.WirePlatform(DepsOf(pool, now)), host.WireInventory(DepsOf(pool, nil)), host.WireCrm(DepsOf(pool, now)), host.WireTasks(DepsOf(pool, nil)), host.WireDispatch(DepsOf(pool, nil)), host.WireOrders(DepsOf(pool, appsNow)), host.WireNotifications(DepsOf(pool, nil)), host.WireCompanySettings(DepsOf(pool, appsNow)), wiring.Issuer, wiring.StampValidator,
		host.WithAudit(audit.NewWriter(pool, SilentLogger(), time.Now), SilentLogger(), otel.GetMeterProvider(), time.Now),
		host.WithHome(host.WireHome(DepsOf(pool, homeNow))),
		host.WithPurchase(purchase),
		host.WithPeople(host.WirePeople(DepsOf(pool, now))),
		host.WithExports(host.WireExports(DepsOf(pool, time.Now), &MemoryObjects{Objects: map[string][]byte{}},
			exportsbuilders.From(exportfiles.ITC04(purchase.Queries.Itc04)))))))
	t.Cleanup(srv.Close)
	return HTTPFixture{
		URL:     srv.URL,
		Issuer:  wiring.Issuer,
		Pool:    pool,
		App:     wiring.App,
		Persons: wiring.Persons,
		Stamps:  wiring.StampCache,
		Janitor: wiring.Janitor,
	}
}

// evictStamp drops the person's cached security stamp so the next freshness
// check reads the stored (rotated) one. The fixtures without the cascade need it
// between a stamp-rotating change and a fresh login of the same person; the
// cascade fixture does it through the subscriber.
func (f HTTPFixture) EvictStamp(t *testing.T, personID string) {
	t.Helper()
	if err := f.Stamps.Invalidate(t.Context(), person.ID(personID)); err != nil {
		t.Fatalf("evict stamp: %v", err)
	}
}

// registeredTenant captures the IDs + access token of a freshly-
// registered tenant + admin login. Convenience for cross-tenant
// scenarios that always need both registration + an authenticated
// caller.
type RegisteredTenant struct {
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
func (f HTTPFixture) RegisterAndLogin(t *testing.T, namePrefix string) RegisteredTenant {
	t.Helper()
	reg := f.RegisterOnly(t, namePrefix)
	// The admin holds a temporary credential (flag set, enforced by the API); these
	// fixtures are about everything else, so clear it. The forced-change flow has
	// its own tests (must_change_password_integration_test.go).
	identitytest.ClearMustChangePassword(t, f.Pool, reg.Email)
	login := f.LoginPair(t, reg.Email, reg.Password)
	reg.AccessToken, reg.RefreshToken = login.AccessToken, login.RefreshToken
	return reg
}

// fixtureFakers is the generator per test, not per fixture: a helper that hand-builds a fixture
// (a struct literal, wiredFixture) still shares the test's run-unique token, so a value created
// earlier in the test stays findable by the token the test searches with, and a member's
// generated name carries the label the test looked for.
var fixtureFakers sync.Map

// gen returns this test's value generator (see internal/common/faketest).
func (f HTTPFixture) Gen(t *testing.T) *faketest.Faker {
	t.Helper()
	v, _ := fixtureFakers.LoadOrStore(t.Name(), faketest.New(t))
	return v.(*faketest.Faker)
}

// registerOnly registers a fresh tenant with its admin and does NOT log in: the
// admin still holds the temporary credential (must_change_password).
func (f HTTPFixture) RegisterOnly(t *testing.T, namePrefix string) RegisteredTenant {
	t.Helper()
	gen := f.Gen(t)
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
	regOut, err := f.App.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: slugVO, LegalName: gen.Company() + " Pharma Pvt Ltd", DisplayName: namePrefix,
		AdminEmail: adminEmail, AdminPassword: password, AdminFirstName: gen.FirstName(), AdminLastName: gen.LastName(),
	})
	if err != nil {
		t.Fatalf("register %s: %v", namePrefix, err)
	}
	return RegisteredTenant{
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
func (f HTTPFixture) MintPlatformToken(t *testing.T, operatorPersonID string) string {
	t.Helper()
	return MintOperatorJWT(t, f, operatorPersonID, nil, false)
}

// mintPlatformTokenWith mints a platform-operator JWT that always carries
// platform.tenants.create plus the standard operator permissions and any
// extra permissions; superUser sets the is_super_user claim.
func (f HTTPFixture) MintPlatformTokenWith(t *testing.T, perms []string, superUser bool) string {
	t.Helper()
	return MintOperatorJWT(t, f, "",
		append([]string{permission.IdentityPermissions.Platform.TenantsCreate}, perms...), superUser)
}

// wiredFixture is the fixture over a hand-built server's identity wiring, for tests that do not
// use newHTTPFixture but mint operators too.
func WiredFixture(pool *pgxpool.Pool, w host.IdentityWiring) HTTPFixture {
	return HTTPFixture{Issuer: w.Issuer, Pool: pool, App: w.App, Persons: w.Persons, Stamps: w.StampCache}
}

// mintOperatorJWT is the shared body behind the fixture helpers.
func MintOperatorJWT(t *testing.T, f HTTPFixture, operatorPersonID string, extra []string, superUser bool) string {
	t.Helper()
	return MintOperatorJWTExact(t, f, operatorPersonID, append([]string{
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
func MintOperatorJWTExact(t *testing.T, f HTTPFixture, operatorPersonID string, perms []string, superUser bool) string {
	t.Helper()
	return MintOperatorJWTSteppedUp(t, f, operatorPersonID, perms, superUser, time.Time{})
}

// mintOperatorJWTSteppedUp is [mintOperatorJWTExact] whose session last stepped up at stepUpAt (zero: never).
func MintOperatorJWTSteppedUp(t *testing.T, f HTTPFixture, operatorPersonID string, perms []string, superUser bool, stepUpAt time.Time) string {
	t.Helper()
	if operatorPersonID == "" {
		operatorPersonID = ids.NewV7().String()
	}
	suffix := operatorPersonID[len(operatorPersonID)-12:]
	addr, err := email.New("operator-" + suffix + "@platform.test")
	if err != nil {
		t.Fatalf("operator email: %v", err)
	}
	op, err := person.New(person.ID(operatorPersonID), addr, "Platform", "Operator", TestNow)
	if err != nil {
		t.Fatalf("operator person.New: %v", err)
	}
	if err := f.Persons.Add(t.Context(), op); err != nil {
		t.Fatalf("operator persons.Add: %v", err)
	}
	sl, err := slug.New("operator-" + suffix)
	if err != nil {
		t.Fatalf("operator slug: %v", err)
	}
	reg, err := f.App.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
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

func (f HTTPFixture) PostJSON(t *testing.T, path string, body any) HttpResp {
	t.Helper()
	return f.Do(t, http.MethodPost, path, "", body)
}

func (f HTTPFixture) AuthedJSON(t *testing.T, method, path, token string, body any) HttpResp {
	t.Helper()
	return f.Do(t, method, path, token, body)
}

func (f HTTPFixture) Do(t *testing.T, method, path, token string, body any) HttpResp {
	t.Helper()
	return f.DoWithHeaders(t, method, path, token, body, nil)
}

// doWithHeaders is [httpFixture.do] plus extra request headers (for example
// the ADR 0039 X-Tenant-Id operator scope header).
func (f HTTPFixture) DoWithHeaders(t *testing.T, method, path, token string, body any, headers map[string]string) HttpResp {
	t.Helper()
	r, err := f.TryDo(t.Context(), method, path, token, body, headers)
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
func (f HTTPFixture) readOverridesVersion(ctx context.Context, overridesPath, token string, headers map[string]string) string {
	r, err := f.TryDo(ctx, http.MethodGet, strings.TrimSuffix(overridesPath, "/permission-overrides"), token, nil, headers)
	if err != nil || r.Status != http.StatusOK {
		return overridesVersionNotShown
	}
	var u ports.UserDto
	if err := json.Unmarshal(r.Body, &u); err != nil || u.OverridesVersion == "" {
		return overridesVersionNotShown
	}
	return u.OverridesVersion
}

// overridesVersion is the version a caller who IS shown the member's overrides
// reads; it fails the test when the read shows none.
func (f HTTPFixture) OverridesVersion(t *testing.T, token, membershipID string) string {
	t.Helper()
	u := f.GetUser(t, token, membershipID)
	if u.PermissionOverrides == nil || u.OverridesVersion == "" {
		t.Fatalf("GET /users/%s shows this caller no overrides_version (overrides %+v)", membershipID, u.PermissionOverrides)
	}
	return u.OverridesVersion
}

// rawBody is a request body sent byte for byte (malformed, duplicate-key and other
// hand-written JSON); every other body value is JSON-encoded.
type RawBody string

// tryDo is the request primitive behind [httpFixture.doWithHeaders]. It returns the
// error instead of failing the test, so goroutines (race tests) can use it:
// t.Fatalf is only legal on the test's own goroutine.
func (f HTTPFixture) TryDo(ctx context.Context, method, path, token string, body any, headers map[string]string) (HttpResp, error) {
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
	case RawBody:
		buf = strings.NewReader(string(b))
	default:
		enc := &bytes.Buffer{}
		if err := json.NewEncoder(enc).Encode(body); err != nil {
			return HttpResp{}, fmt.Errorf("encode body: %w", err)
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
		return HttpResp{}, fmt.Errorf("new request: %w", err)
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
			req.Header.Set("X-Tenant-Scope-Reason", "http support ticket")
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return HttpResp{}, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return HttpResp{}, fmt.Errorf("read body: %w", err)
	}
	return HttpResp{Status: resp.StatusCode, Body: respBody, Header: resp.Header}, nil
}

func DecodeError(t *testing.T, body []byte) ports.ErrorResponse {
	t.Helper()
	var er ports.ErrorResponse
	if err := json.Unmarshal(body, &er); err != nil {
		t.Fatalf("decode error: %v body=%s", err, body)
	}
	return er
}
