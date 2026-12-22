// Package pgtest provides the Postgres bootstrap for integration tests
// across every module: ONE migrated template database per package (built
// once, in TestMain), and a clone of it per test (CREATE DATABASE ...
// TEMPLATE, tens of milliseconds) that is dropped when the test ends. One
// isolation pattern for every package: tests are parallel by default and
// never see another test's rows.
//
// CANON SOURCES:
//   - PostgreSQL template databases (CREATE DATABASE ... TEMPLATE): a file-level
//     copy of the migrated schema, the pattern behind pgtestdb and the river
//     test suite's per-test databases.
//   - Brandur Leach — per-test databases or schemas over per-test cleanup.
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
//	    t.Parallel()                          // every test has its own clone database
//	    pool := sharedPG.Pool(t)
//	    tenantID := tenant.ID(ids.NewV7().String())
//	    ctx := tenancy.WithID(t.Context(), tenancy.ID(tenantID.String()))
//	    // ... test against pool with tenant_id GUC bound
//	}
package pgtest
