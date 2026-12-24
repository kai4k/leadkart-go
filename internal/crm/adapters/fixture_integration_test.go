//go:build integration

// fixture_integration_test.go — TestMain + shared pool for the
// crm/adapters integration test package.
//
// PERFORMANCE SHAPE (Go+Postgres canon per Brandur Leach / TDL Wild
// Workouts / mattermost-server):
//
//   - ONE Postgres testcontainer per test PACKAGE, bootstrapped in
//     TestMain (~10s one-time cost).
//   - ONE shared pgxpool used by every test in the package (pgxpool is
//     goroutine-safe; multiplexes per-tx connections via Acquire).
//   - Per-test isolation via fresh tenant_id + RLS GUC binding —
//     every test that's tenant-scoped uses uuid.NewV7() for its
//     tenant.ID and binds it to ctx via tenancy.WithID(). RLS ensures
//     no other parallel test's rows are visible.
//   - t.Parallel() everywhere — every test owns a clone database of the
//     migrated template, so cross-tenant scans (the outbox forwarder) see
//     only that test's rows.
//
// Per-file factories (withTenantCtx, newSnapshot) stay in the files
// that own them — this fixture only owns the shared infrastructure
// (TestMain, sharedPG, crmRepoFixture).

package adapters_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// sharedPG is the per-package Postgres container + app-role pool. Set
// by TestMain; consumed by every test via crmRepoFixture /
// sharedPG.Pool(t).
//
// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

// TestMain is the package-scoped bootstrap. Spins ONE container,
// applies migrations, provisions the leadkart_app role with grants
// on the crm + identity schemas. Wraps m.Run() with goleak's
// after-test goroutine-leak check (was previously in
// testmain_integration_test.go; merged here so all bootstrap
// discipline lives in one file).
func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) {
		sharedPG = c
	})

	// Goroutine-leak check happens AFTER container cleanup;
	// testcontainers' reaper goroutine + pgxpool's background
	// health-check are ignored because they're managed by their
	// respective libraries' shutdowns (already invoked by
	// pgtest.RunMain's defer).
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// crmRepoFixture returns the shared package-scoped Postgres pool. Each
// caller gets the SAME pool — isolation between tests comes from
// fresh tenant_ids + RLS, NOT from per-test database state.
//
// Function signature preserved from the previous per-test-container
// shape so existing tests don't need to change their call sites — just
// add t.Parallel() at the top.
func crmRepoFixture(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return sharedPG.Pool(t)
}

// withTenantCtx attaches a tenant ID to the context so the
// repository's tenant-scoped reads have a target tenant. Mirrors what
// the HTTP middleware does in production.
func withTenantCtx(ctx context.Context, tenantID uuid.UUID) context.Context {
	return tenancy.WithID(ctx, tenancy.ID(tenantID.String()))
}

// withTenantCtxFromString is a string-input convenience over
// withTenantCtx so the helper signature matches the wire envelope
// (string TenantID per the C2 fix).
func withTenantCtxFromString(ctx context.Context, tenantID string) context.Context {
	parsed, err := uuid.Parse(tenantID)
	if err != nil {
		panic("test: tenantID must be a uuid: " + err.Error())
	}
	return withTenantCtx(ctx, parsed)
}
