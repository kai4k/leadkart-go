//go:build integration

// arch-test:raw-sql-reason — the container fixture: creates the app role, truncates the shared tables and resets a connection
//   before it goes back to the pool. Schema and session administration, not row access.

package pgtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// Config configures the shared container's bootstrap for THIS test package.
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
type Config struct {
	// TruncateSchemas is the list of schemas TruncateAll wipes (the module's
	// own schema, plus identity when its tests seed tenants or persons). The
	// shared "common" schema is always included.
	TruncateSchemas []string

	// PreserveTables are migration-seeded config/reference tables
	// (qualified "schema.table") that TruncateAll must NOT wipe — e.g.
	// platform.lead_tiers, whose seed rows the marketplace availability
	// check depends on. Production never truncates these; the test
	// harness mirrors that.
	PreserveTables []string
}

// Container wraps the package's database + the app-role pool.
// Created once per package via RunMain; returned by Pool() to every
// test. Closed automatically when TestMain exits.
type Container struct {
	pool     *pgxpool.Pool
	server   *Server
	ownerDSN string
	appDSN   string
	cfg      Config
}

// Pool returns the shared app-role pgxpool. Safe to call from every
// test in the package — pgxpool is goroutine-safe and the underlying
// connections multiplex per-tx via Acquire().
func (c *Container) Pool() *pgxpool.Pool { return c.pool }

// AppDSN returns the connection string used by the app role. Useful
// for tests that need a raw *sql.DB or a second pool with different
// pool config.
func (c *Container) AppDSN() string { return c.appDSN }

// OwnerDSN returns the connection string used by the owner (superuser)
// role. Useful for TRUNCATE / bypass-RLS reads in test helpers.
func (c *Container) OwnerDSN() string { return c.ownerDSN }

// TruncateAll wipes data from every table in the configured TruncateSchemas
// schemas (preserving the goose_db_version migration ledger). Two uses:
//
//   - cross-tenant isolation — outbox forwarder tests, platform-scope reads,
//     "expect zero rows globally" assertions. Most tests do not need this: a
//     fresh tenant_id per test is isolated by RLS already.
//   - a PLAN GATE taking the storage of the tables it prices, as the first
//     statement of the test, before it seeds them. A give-back returns a
//     table's pages at the end of the test ([GiveBack]), but a table a test
//     seeds without giving back keeps its rows, and its rows are what the
//     next gate's plan is priced on. TRUNCATE is the only statement that takes
//     the storage whatever any other session holds (see [GiveBack] for the
//     measurement), so it is what a gate whose plan is priced on a table a
//     sibling test bulk-seeds should call first.
//
// Discovers tables via pg_tables at call time (no hardcoded list — safe
// across schema evolution). Uses the owner-role DSN to bypass RLS.
// It takes an ACCESS EXCLUSIVE lock on every table, so it is for serial tests
// only (requireSerial) and must come BEFORE the test seeds its fixtures.
func (c *Container) TruncateAll(t testing.TB) {
	t.Helper()
	requireSerial(t, "TruncateAll")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	db, err := sql.Open("pgx", c.ownerDSN)
	if err != nil {
		t.Fatalf("pgtest.TruncateAll: open owner DB: %v", err)
	}
	defer func() { _ = db.Close() }()

	preserve := make(map[string]bool, len(c.cfg.PreserveTables))
	for _, p := range c.cfg.PreserveTables {
		preserve[p] = true
	}

	schemaList := "'" + strings.Join(c.cfg.TruncateSchemas, "','") + "'"
	q := `SELECT schemaname, tablename
	      FROM pg_tables
	      WHERE schemaname IN (` + schemaList + `)
	        AND tablename NOT LIKE 'goose_%'`
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		t.Fatalf("pgtest.TruncateAll: list tables: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var tables []string
	for rows.Next() {
		var schema, table string
		if err := rows.Scan(&schema, &table); err != nil {
			t.Fatalf("pgtest.TruncateAll: scan: %v", err)
		}
		if preserve[schema+"."+table] {
			continue // migration-seeded config table — leave its rows intact
		}
		tables = append(tables, `"`+schema+`"."`+table+`"`)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("pgtest.TruncateAll: iterate: %v", err)
	}
	if len(tables) == 0 {
		return
	}

	stmt := "TRUNCATE " + strings.Join(tables, ", ") + " RESTART IDENTITY CASCADE"
	if _, err := db.ExecContext(ctx, stmt); err != nil {
		t.Fatalf("pgtest.TruncateAll: TRUNCATE failed: %v\nstmt: %s", err, stmt)
	}
}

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
	c.pool.Close()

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
// (Container.Analyze) and gives its rows, pages and statistics back (Container.GiveBack); nothing
// else in a test run needs vacuuming.
func setupContainer(ctx context.Context, cfg Config) (*Container, error) {
	bootCtx, cancel := context.WithTimeout(ctx, serverWorkLimit)
	defer cancel()

	server := NewServer()
	db, err := server.clone(bootCtx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("bootstrap: %w", err), server.Close())
	}

	poolCfg, err := pgxpool.ParseConfig(db.AppDSN)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("pgxpool.ParseConfig: %w", err), server.Close())
	}
	poolCfg.AfterRelease = resetSession
	pool, err := pgxpool.NewWithConfig(bootCtx, poolCfg)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("pgxpool.NewWithConfig: %w", err), server.Close())
	}

	return &Container{
		pool:     pool,
		server:   server,
		ownerDSN: db.OwnerDSN,
		appDSN:   db.AppDSN,
		cfg:      normalizeConfig(cfg),
	}, nil
}

// startPostgres boots the harness's Postgres container; args are added to the server's command.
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
		if _, err := conn.Exec(ctx, "ROLLBACK"); err != nil {
			return false
		}
	}
	_, err := conn.Exec(ctx, "RESET ALL")
	return err == nil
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
	create := fmt.Sprintf(`DO $$ BEGIN CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOINHERIT NOCREATEROLE NOCREATEDB;
		EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END $$`, appRoleName, appRolePasswd)
	if _, err := gooseDB.ExecContext(ctx, create); err != nil {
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

// normalizeConfig prepends the universal "common" schema — the shared
// watermill-sql outbox relay + cross-cutting infra every module reads and
// writes (ADR 0064/0067) — to TruncateSchemas. Without it, per-module fixtures
// (whose list names only their own schema) leave common.outbox un-truncated,
// so its rows accumulate across tests and outbox-count assertions see stale
// rows.
func normalizeConfig(cfg Config) Config {
	cfg.TruncateSchemas = dedupeSchemas(append([]string{"common"}, cfg.TruncateSchemas...))
	return cfg
}

// dedupeSchemas removes duplicate schema names (preserving first-seen
// order) so a `GRANT ... ON SCHEMA a, b` list never names a schema twice
// — Postgres rejects "schema X specified more than once". Needed because
// "app"/"common" are now prepended unconditionally and a package's Config
// may also list them.
func dedupeSchemas(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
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
