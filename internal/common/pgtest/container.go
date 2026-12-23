//go:build integration

package pgtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // pgx driver for database/sql (goose)
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// Fixed test-only role credentials. NOT a configurable secret —
// hardcoded by design so the arch-test discipline doesn't flag the
// pgtest package for "password field on non-input DTO" (this is test
// infrastructure provisioning a known role inside an ephemeral
// container; the secret value is intentionally constant for repro).
const (
	appRoleName    = "leadkart_app"
	appRolePasswd  = "leadkart_app_pw" //nolint:gosec // hardcoded test-only role; ephemeral container
	dbName         = "leadkart_test"
	ownerRole      = "leadkart"
	ownerPasswdLit = "leadkart_test" //nolint:gosec // hardcoded test-only role; ephemeral container
)

// Config configures the template bootstrap for THIS test package.
//
// The application role's privileges are NOT configured here: migration
// 20260606000001 grants leadkart_app everything the application needs, and
// the harness only creates the (non-superuser) role BEFORE running migrations,
// exactly as docker/postgres/init.sql does in production. So tests run on the
// grants production gets; a missing grant fails a test instead of being papered
// over by the fixture.
//
// App role credentials are fixed test-only constants (see top of file).
// Not exposed via Config to keep the surface tight + satisfy arch-test
// discipline (no password fields on non-input DTOs).
type Config struct{}

// Container is a test package's source of databases. Every test that touches Postgres asks it
// for its own: [Container.Pool], [Container.AppDSN] and [Container.OwnerDSN] take the test, and the
// first call of a test (or of any of its subtests) clones the migrated template into a database
// that test alone uses and drops it when the test ends. Later calls, from helpers or subtests,
// return the same database, so a test's rows are seen by its helpers and never by another test.
type Container struct {
	server *Server
	cfg    Config

	mu   sync.Mutex
	live map[string]*testDB // root test name -> its database
}

// testDB is one test's database while the test, or any of its subtests, is running.
type testDB struct {
	db   Database
	pool *pgxpool.Pool
	refs int
}

// rootOf is the name of the top-level test t belongs to: a subtest shares its parent's database.
func rootOf(t testing.TB) string {
	root, _, _ := strings.Cut(t.Name(), "/")
	return root
}

// of returns t's database, cloning it on the first call and dropping it when the last test using it ends.
func (c *Container) of(t testing.TB) *testDB {
	t.Helper()
	root := rootOf(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.live[root]
	if !ok {
		d = c.open(t, root)
		c.live[root] = d
	}
	d.refs++
	t.Cleanup(func() { c.release(t, root, d) })
	return d
}

func (c *Container) open(t testing.TB, root string) *testDB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	db, err := c.server.clone(ctx)
	if err != nil {
		t.Fatalf("pgtest: clone the template: %v", err)
	}
	poolCfg, err := pgxpool.ParseConfig(db.AppDSN)
	if err != nil {
		t.Fatalf("pgtest: parse app DSN: %v", err)
	}
	poolCfg.AfterRelease = resetSession
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("pgtest: open pool: %v", err)
	}
	owner, err := pgx.Connect(ctx, db.OwnerDSN)
	if err != nil {
		t.Fatalf("pgtest: connect as owner: %v", err)
	}
	defer func() { _ = owner.Close(ctx) }()
	recordStartAs(t, root, owner)
	return &testDB{db: db, pool: pool}
}

// release ends one test's use of its database; the last one closes the pool and drops it.
func (c *Container) release(t testing.TB, root string, d *testDB) {
	c.mu.Lock()
	d.refs--
	last := d.refs == 0
	if last {
		delete(c.live, root)
	}
	c.mu.Unlock()
	if !last {
		return
	}
	d.pool.Close()
	c.server.drop(t, d.db.Name)
}

// Pool is t's application-role pool, on the database t alone uses.
func (c *Container) Pool(t testing.TB) *pgxpool.Pool { t.Helper(); return c.of(t).pool }

// AppDSN is the application role's connection string for t's database, for a raw *sql.DB or a
// second pool with its own settings.
func (c *Container) AppDSN(t testing.TB) string { t.Helper(); return c.of(t).db.AppDSN }

// OwnerDSN is the schema owner's (superuser) connection string for t's database, for the reads and
// schema changes the application role may not make.
func (c *Container) OwnerDSN(t testing.TB) string { t.Helper(); return c.of(t).db.OwnerDSN }

// RunMain is the canonical TestMain entry point. Spins ONE postgres
// container, applies migrations, provisions the leadkart_app role with
// the configured grants, calls the supplied setup callback with the
// wired *Container (caller assigns to package-level sharedPG), THEN
// runs m.Run(). Returns the exit code; caller MUST call os.Exit on it.
//
// The setup callback runs INSIDE RunMain BEFORE m.Run() — this is the
// load-bearing ordering. The previous API (which returned the
// *Container after m.Run had already finished) made the canonical
// `var sharedPG *Container; ... sharedPG = c` pattern broken because
// sharedPG was nil during test execution. setup-callback enforces the
// correct order at compile time.
//
// Failure modes (Postgres image pull failure, migration failure, role
// grant failure) all surface as fmt-printed errors + exit code 1
// returned WITHOUT m.Run() being invoked. The setup callback is
// also not invoked on failure.
//
// No goleak wrapping — packages that want goleak run it after RunMain
// returns (before os.Exit). See identity/adapters/fixture_integration_test.go
// for the canonical wiring.
func RunMain(m *testing.M, cfg Config, setup func(*Container)) int {
	c, err := setupContainer(context.Background(), cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest.RunMain: setup: %v\n", err)
		return 1
	}

	if setup != nil {
		setup(c)
	}

	code := m.Run()

	if err := c.server.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest.RunMain: close: %v\n", err)
	}

	return code
}

// setupContainer is the actual bootstrap — pulled out of RunMain so
// error handling stays linear and the function is unit-testable if we
// later want to add a fake-container path.
//
// The package gets a copy of the migrated template on the harness's [Server]. A server of this
// binary's own runs without autovacuum, as docker/compose.testdb.yml does: its ANALYZE fired mid-run
// on the tables the plan gates share (identity role_assignments, roles, memberships, the audit log),
// so a gate's statistics depended on the wall clock. Every gate gathers its own as the owner
// (Container.Analyze) on its own clone, which is dropped with the test; nothing else in a test run
// needs vacuuming.
func setupContainer(ctx context.Context, cfg Config) (*Container, error) {
	return &Container{server: NewServer(), cfg: cfg, live: map[string]*testDB{}}, nil
}

func startPostgres(ctx context.Context, args ...string) (*postgres.PostgresContainer, error) {
	c, err := postgres.Run(ctx,
		"postgres:17-alpine",
		postgres.WithDatabase(dbName),
		postgres.WithUsername(ownerRole),
		postgres.WithPassword(ownerPasswdLit),
		testcontainers.WithCmdArgs(args...),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("postgres.Run: %w", err)
	}
	return c, nil
}

// sessionResetLimit bounds the RESET ALL a released connection runs before it goes back to the pool.
const sessionResetLimit = 5 * time.Second

// resetSession puts every setting of a released connection back to its default before the pool hands
// it to the next test (RESET ALL: planner switches, app.tenant_id and the other placeholder settings
// RLS reads). The pool has no session reset of its own, so a test that SETs at session level would
// otherwise leak its setting to whichever test is handed the connection next, and that test's verdict
// would depend on the order. A connection that cannot be reset is destroyed, never reused.
//
// A transaction a test left open goes with it. pgx does not roll back on a cancelled context, so a
// test that fails between Begin and Rollback (or whose Rollback fails) returns its connection to the
// pool inside the transaction: RESET ALL then succeeds inside it, the next Begin joins that
// transaction instead of starting one, and the snapshot the transaction holds keeps every row the run
// has deleted visible, so no VACUUM can reclaim a page for the rest of the package — the tables the
// plan gates share grow unchecked and later gates plan on them (measured 2026-12-22).
func resetSession(conn *pgx.Conn) bool {
	ctx, cancel := context.WithTimeout(context.Background(), sessionResetLimit)
	defer cancel()
	if conn.PgConn().TxStatus() != 'I' {
		if err := queries(conn).RollbackTransaction(ctx); err != nil {
			return false
		}
	}
	return queries(conn).ResetSessionSettings(ctx) == nil
}

// applyMigrations creates the application role (empty of privileges, exactly as
// docker/postgres/init.sql does in production) and THEN runs goose up, so
// migration 20260606000001 grants it what the application needs. Creating the
// role first is what lets the migration's grants apply (it is a no-op when the
// role does not exist).
func applyMigrations(ctx context.Context, ownerDSN, migDir string) error {
	gooseDB, err := goose.OpenDBWithDriver("pgx", ownerDSN)
	if err != nil {
		return fmt.Errorf("goose open: %w", err)
	}
	defer func() { _ = gooseDB.Close() }()

	// Roles belong to the whole server, where other databases and other runs may have made it already.
	if err := createAppRole(ctx, ownerDSN); err != nil {
		return fmt.Errorf("create %s: %w", appRoleName, err)
	}
	if err := pg.EnsureGooseDialect(); err != nil {
		return fmt.Errorf("set dialect: %w", err)
	}
	if err := goose.UpContext(ctx, gooseDB, migDir); err != nil {
		return fmt.Errorf("goose up: %w", err)
	}
	return nil
}

// createAppRole creates the application role unless it exists: a duplicate_object, or a unique_violation when two runs race to create it,
// is the role already being there.
func createAppRole(ctx context.Context, ownerDSN string) error {
	conn, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	err = typed(conn, phName, quoteName(appRoleName), phPassword, quoteLiteral(appRolePasswd)).CreateAppRole(ctx)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && (pgErr.Code == "42710" || pgErr.Code == "23505") {
		return nil
	}
	return err
}

// findMigrationsDir walks up from the current working directory until
// it finds a go.mod, then returns <repo>/migrations. Lets pgtest live
// in internal/common/ and find migrations regardless of which test
// package imported it.
func findMigrationsDir() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			migDir := filepath.Join(dir, "migrations")
			if _, err := os.Stat(migDir); err != nil {
				return "", fmt.Errorf("migrations dir not found at %s: %w", migDir, err)
			}
			return migDir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("walked to filesystem root without finding go.mod (started at %s)", wd)
		}
		dir = parent
	}
}

func terminate(c *postgres.PostgresContainer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return c.Terminate(ctx)
}
