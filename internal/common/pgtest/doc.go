// Package pgtest provides the SHARED testcontainer + migration bootstrap
// for integration tests across every module. Replaces the per-test
// container anti-pattern (15s per test × 60 tests = 15min) with the
// canon Go+Postgres pattern: ONE container per package, applied via
// TestMain; tests get isolation via RLS-tenant partitioning (the
// preferred path, parallel-safe) or Isolate (the fallback for
// cross-tenant tests).
//
// CANON SOURCES:
//   - Brandur Leach "Postgres at Stripe" — shared container, per-test tx
//     or per-test tenant. Used in production for Stripe's Ruby tests +
//     the river queue Go test suite.
//   - TDL Wild Workouts — shared container per package, per-test reset
//     (Firestore.Reset or MySQL TRUNCATE). Same shape; we picked
//     RLS-tenant partitioning where possible because our domain is
//     already tenant-sharded.
//   - mattermost-server — postgres TRUNCATE per test (used here as
//     fallback via Isolate).
//   - pgx test suite (Jack Christensen) — shared container + tx rollback.
//
// USAGE in a test package (its files carry the integration build tag; the container and the helpers
// that need it are integration-only, the lazy pool is not):
//
//	package adapters_test
//
//	import "github.com/leadkart/leadkart-go/internal/common/pgtest"
//
//	var sharedPG *pgtest.Container
//
//	func TestMain(m *testing.M) {
//	    code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) {
//	        sharedPG = c   // ← runs BEFORE m.Run() so tests see non-nil
//	    })
//	    os.Exit(code)
//	}
//
//	func TestThing(t *testing.T) {
//	    t.Parallel()                          // parallel-safe — RLS isolates; a serial test that needs an empty database calls sharedPG.Isolate(t) for its own clone
//	    pool := sharedPG.Pool()
//	    tenantID := tenant.ID(ids.NewV7().String())
//	    ctx := tenancy.WithID(t.Context(), tenancy.ID(tenantID.String()))
//	    // ... test against pool with tenant_id GUC bound
//	}
package pgtest
