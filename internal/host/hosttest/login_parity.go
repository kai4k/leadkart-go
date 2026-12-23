//go:build integration

package hosttest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// newHTTPChainFixture is newHTTPFixtureWith behind buildPublicChain: trusted BFF at
// loopback, generous route limits (the parity runs send dozens of logins) and the
// caller's own config tweaks. Each caller picks a distinct X-Forwarded-For so its
// requests land in its own limiter bucket.
func NewHTTPChainFixture(t *testing.T, mutate func(*config.AppConfig)) (HTTPFixture, host.IdentityWiring) {
	t.Helper()
	return NewHTTPChainFixtureOf(t, mutate, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return crmapp.Application{}, host.WireOrders(DepsOf(pool, nil)), nil
	})
}

// newHTTPChainFixtureOf is newHTTPChainFixture with the CRM and Orders modules and the server options
// compose builds (a test that needs the real CRM, or a module wired over another).
func NewHTTPChainFixtureOf(t *testing.T, mutate func(*config.AppConfig),
	compose func(*pgxpool.Pool, host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption),
) (HTTPFixture, host.IdentityWiring) {
	t.Helper()
	return newHTTPChainFixtureWith(t, mutate, compose, nil)
}

// newHTTPChainFixtureWith is newHTTPChainFixtureOf with Inventory composed by inventoryOf (nil: the host's
// own wiring on the fixture's pool), for a test that serves Inventory from a pool of its own.
func newHTTPChainFixtureWith(t *testing.T, mutate func(*config.AppConfig),
	compose func(*pgxpool.Pool, host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption),
	inventoryOf func(*pgxpool.Pool) inventoryapp.Application,
) (HTTPFixture, host.IdentityWiring) {
	t.Helper()
	pool := StartWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	// The Go http harness runs staff MFA optional (spec "Two-step sign-in: order and modes"): a person
	// with a factor is asked, nobody is forced to enrol; the enrolment tests set required.
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	if mutate != nil {
		mutate(&cfg)
	}
	wiring, err := host.WireIdentity(host.NewDeps(pool, NewTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	// as main: the writes the chain refuses before routing are audited over the live route table
	routes := &host.RouteIndex{}
	mw, err := host.BuildPublicChain(cfg, SilentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now,
		host.NewRefusalAudit(audit.NewWriter(pool, SilentLogger(), time.Now), SilentLogger(), otel.GetMeterProvider().Meter("leadkart/api"), wiring.Issuer, wiring.StampValidator, routes, time.Now))
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	crm, orders, opts := compose(pool, wiring)
	// Inventory's catalogue kinds wired, as cmd/api wires them, so the catalogue http reaches its handlers.
	inventory := host.WireInventory(DepsOf(pool, nil))
	if inventoryOf != nil {
		inventory = inventoryOf(pool)
	}
	srv := httptest.NewServer(mw(host.NewServer(SilentLogger(), wiring.App, host.WirePlatform(DepsOf(pool, time.Now)), inventory, crm, host.WireTasks(DepsOf(pool, nil)), host.WireDispatch(DepsOf(pool, nil)), orders, host.WireNotifications(DepsOf(pool, nil)), host.WireCompanySettings(DepsOf(pool, nil)), wiring.Issuer, wiring.StampValidator, append(opts, host.WithBulkImports(wiring.BulkImport), host.WithRouteIndex(routes), host.WithStepUpWindow(cfg.Identity.StaffMfa == config.StaffMfaRequired, wiring.StampValidator.HoldsSecondFactor))...)))
	t.Cleanup(srv.Close)
	return HTTPFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, App: wiring.App, Persons: wiring.Persons, Stamps: wiring.StampCache}, wiring
}

// surface is everything a client can see of one answer, minus what legitimately
// differs per request (Date, the correlation id) and Retry-After, which is a
// countdown to a wall-clock instant and is compared separately with a tolerance.
type Surface struct {
	Status int
	body   string
	header string
}

func SurfaceOf(r HttpResp) Surface {
	h := r.Header.Clone()
	for _, k := range []string{"Date", "X-Correlation-Id", "Retry-After"} {
		h.Del(k)
	}
	lines := make([]string, 0, len(h))
	for k, v := range h {
		lines = append(lines, k+": "+strings.Join(v, ", "))
	}
	slices.Sort(lines)
	return Surface{Status: r.Status, body: strings.TrimSpace(string(r.Body)), header: strings.Join(lines, "\n")}
}

type LoginKind struct {
	Name, Email, Password string
	Xff                   string
}

// seedLoginKinds creates one address of every kind a login can meet.
func SeedLoginKinds(t *testing.T, f HTTPFixture) []LoginKind {
	t.Helper()
	known := f.RegisterOnly(t, "known")
	deactivated := f.RegisterOnly(t, "deact")
	suspended := f.RegisterOnly(t, "susp")
	identitytest.SetPersonFlags(t.Context(), t, f.Pool, deactivated.Email, false, false, "")
	// A global suspension (fix round 13, item 1): the person is "active", the flag is the ban.
	identitytest.SetPersonFlags(t.Context(), t, f.Pool, suspended.Email, true, true, "parity")
	// A person with no membership at all (off-boarded): added through the repository. They hold
	// no login (a login is a company's, ADR 0079 amendment), so any password is a wrong one.
	const noMemberPassword = "Correct-Horse-Battery-9!x"
	noMemberEmail := "nomember-" + ids.NewV7().String()[24:] + "@http.test"
	addr, _ := email.New(noMemberEmail)
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "No", "Member", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	unknown := "nobody-" + ids.NewV7().String()[24:] + "@http.test"
	return []LoginKind{
		{"known", known.Email, known.Password, "198.51.100.11"},
		{"deactivated", deactivated.Email, deactivated.Password, "198.51.100.12"},
		{"no membership", noMemberEmail, noMemberPassword, "198.51.100.14"},
		{"suspended", suspended.Email, suspended.Password, "198.51.100.17"},
		{"unknown", unknown, "Whatever-1-password", "198.51.100.15"},
	}
}

func (f HTTPFixture) LoginAs(t *testing.T, k LoginKind, password string) HttpResp {
	t.Helper()
	return f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: k.Email, Password: password, DeviceLabel: "parity"},
		map[string]string{"X-Forwarded-For": k.Xff})
}

func RetryAfter429(t *testing.T, r HttpResp) int {
	t.Helper()
	v, err := strconv.Atoi(r.Header.Get("Retry-After"))
	if err != nil {
		t.Fatalf("429 without a numeric Retry-After: %q", r.Header.Get("Retry-After"))
	}
	return v
}
