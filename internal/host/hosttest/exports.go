//go:build integration

package hosttest

import (
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/host"
)

// NewExportsFixture serves the tree behind the real public chain, with the exports module over an
// in-memory bucket and builders.
func NewExportsFixture(t *testing.T, builders []exportsapp.Builder) (HTTPFixture, *MemoryObjects) {
	t.Helper()
	pool := StartWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := host.WireIdentity(host.NewDeps(pool, NewTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	mw, err := host.BuildPublicChain(cfg, SilentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	store := &MemoryObjects{Objects: map[string][]byte{}}
	srv := httptest.NewServer(mw(host.NewServer(SilentLogger(), wiring.App, host.WirePlatform(DepsOf(pool, time.Now)), host.WireInventory(DepsOf(pool, nil)), host.WireCrm(DepsOf(pool, time.Now)),
		host.WireTasks(DepsOf(pool, nil)), host.WireDispatch(DepsOf(pool, nil)), host.WireOrders(DepsOf(pool, nil)), host.WireNotifications(DepsOf(pool, nil)), host.WireCompanySettings(DepsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		host.WithAudit(audit.NewWriter(pool, SilentLogger(), time.Now), SilentLogger(), otel.GetMeterProvider(), time.Now),
		host.WithExports(host.WireExports(DepsOf(pool, time.Now), store, builders)))))
	t.Cleanup(srv.Close)
	return HTTPFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, App: wiring.App, Persons: wiring.Persons, Stamps: wiring.StampCache}, store
}
