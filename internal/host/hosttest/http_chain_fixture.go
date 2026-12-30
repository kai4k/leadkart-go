//go:build integration

package hosttest

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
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
