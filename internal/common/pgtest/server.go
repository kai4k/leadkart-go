//go:build integration

// server.go: one Postgres server, one database per test. Tests that need a database to themselves
// (platform-wide counts, outbox draining, schema changes) get one without paying a full migration run
// each.
//
// The server is the permanent one of docker/compose.testdb.yml (`task testdb:up`), or the one
// [ServerURLEnv] names; its migrated template outlives the run (template.go). No test starts one of
// its own, so a test that makes a role names it after its database ([Server.EmptyDatabase]).
package pgtest

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
)

const (
	// ServerURLEnv names the permanent test server, as a URL of its maintenance database.
	ServerURLEnv = "LK_TEST_DATABASE_URL"
	// defaultServerURL is docker/compose.testdb.yml's server, used when [ServerURLEnv] is unset.
	defaultServerURL = "postgres://" + ownerRole + ":" + ownerPasswdLit + "@127.0.0.1:5433/" + dbName + "?sslmode=disable"
	// serverWorkLimit bounds one connect, template build, create or drop.
	serverWorkLimit = 3 * time.Minute
	// namespace starts every database name this package makes.
	namespace = "lk_"
	// lockRun keys the advisory lock a run holds while it lives, so others leave its clones alone.
	lockRun = 7040
)

// Database is one test's database on a [Server].
type Database struct {
	Name string
	// OwnerDSN connects as the schema owner (superuser), AppDSN as leadkart_app.
	OwnerDSN, AppDSN string
}

// Server is the Postgres server a test binary uses. It connects on first use, so listing tests or
// running only unit tests touches nothing. Close it from TestMain ([Server.RunMain]).
type Server struct {
	mu sync.Mutex

	url        string // "" = [ServerURLEnv] or the default one, on first use
	migrations string // "" = the repository's
	ns         string // [namespace], or a harness test's own

	conn     *pgx.Conn // holds the run's advisory locks
	run      string
	template string
	seq      int
	clones   map[string]bool // not yet dropped
}

// NewServer returns the permanent test server: the one the environment names, or the default one.
func NewServer() *Server { return &Server{ns: namespace} }

// NewServerAt returns the server at serverURL, with templates built from migrationsDir.
func NewServerAt(serverURL, migrationsDir string) *Server {
	return &Server{url: serverURL, migrations: migrationsDir, ns: namespace}
}

// clonePrefix starts the name of every test database: clonePrefix, run id, "_", number.
func (s *Server) clonePrefix() string { return s.ns + "c_" }

// RunMain runs the package's tests and then lets the server go. The caller passes the result to
// os.Exit.
func (s *Server) RunMain(m *testing.M) int {
	code := m.Run()
	if err := s.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest.Server: %v\n", err)
	}
	return code
}

// Close drops the run's remaining databases and the roles named after them.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	var errs []error
	if s.conn != nil {
		for name := range s.clones {
			errs = append(errs, dropClone(ctx, s.conn, name))
		}
		errs = append(errs, s.conn.Close(ctx))
	}
	s.conn, s.clones, s.template = nil, nil, ""
	return errors.Join(errs...)
}

// Database creates a copy of the migrated template (every migration applied, leadkart_app holding
// production's grants) for t, and drops it when t ends.
func (s *Server) Database(t testing.TB) Database {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	db, err := s.clone(ctx)
	if err != nil {
		t.Fatalf("pgtest.Server: %v", err)
	}
	s.dropAfter(t, db.Name)
	return db
}

// EmptyDatabase creates a database with nothing in it, for a test that runs the migrations itself,
// and drops it when t ends. The application role exists, as docker/postgres/init.sql makes it in
// production. Roles belong to the whole server, which other tests and runs share: name a role the
// test makes [Database.Name] + "_something" (it is dropped with the database), and never commit a
// change to leadkart_app.
func (s *Server) EmptyDatabase(t testing.TB) Database {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	if err := s.start(ctx); err != nil {
		t.Fatalf("pgtest.Server: %v", err)
	}
	if err := createAppRole(ctx, s.url); err != nil {
		t.Fatalf("pgtest.Server: create %s: %v", appRoleName, err)
	}
	db, err := s.create(ctx, "")
	if err != nil {
		t.Fatalf("pgtest.Server: %v", err)
	}
	s.dropAfter(t, db.Name)
	return db
}

// clone copies the migrated template, building it first if need be. The caller drops it.
func (s *Server) clone(ctx context.Context) (Database, error) {
	if err := s.start(ctx); err != nil {
		return Database{}, err
	}
	template, err := s.ensureTemplate(ctx)
	if err != nil {
		return Database{}, fmt.Errorf("template: %w", err)
	}
	return s.create(ctx, template)
}

// create makes a database, a copy of template ("" = an empty one).
func (s *Server) create(ctx context.Context, template string) (Database, error) {
	s.mu.Lock()
	s.seq++
	name := s.clonePrefix() + s.run + "_" + strconv.Itoa(s.seq)
	s.clones[name] = true
	s.mu.Unlock()
	err := s.admin(ctx, func(db pgtestdb.DBTX) error {
		q := typed(db, phName, quoteName(name), phBase, quoteName(template))
		create := q.CreateDatabaseFromTemplate
		if template == "" {
			create = q.CreateDatabase
		}
		if err := create(ctx); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		// The planner's cost model, the one docker/compose.prod.yml gives the production server. Postgres's defaults are not a neutral
		// stand-in: an ordered keyset index read pays random_page_cost for every row it fetches, so at the default 4 the planner prices a
		// bitmap scan of the company's whole slice of the table and a sort of it below the index read that stops after a page, while at
		// the 1.1 production runs (SSDs) the index read wins. A gate planning under the defaults certifies a plan production never
		// runs, in both directions: 2026-12-23, on the production model, TestKeysetProductsPage_UsesIndexUnderRLS went from a bitmap
		// scan to the keyset index it asserts, and the crm follow-ups walk went from one entry a step to ten.
		// On the database, not the session: [resetSession] runs RESET ALL on every connection a test gives back, so a session or
		// startup setting would be gone from the second test that borrows it.
		if err := q.SetPlannerRandomPageCost(ctx); err != nil {
			return fmt.Errorf("set random_page_cost on %s: %w", name, err)
		}
		if err := q.SetPlannerEffectiveCacheSize(ctx); err != nil {
			return fmt.Errorf("set effective_cache_size on %s: %w", name, err)
		}
		return nil
	})
	if err != nil {
		return Database{}, err
	}
	return s.database(name)
}

func (s *Server) database(name string) (Database, error) {
	owner, err := s.dsn(nil, name)
	if err != nil {
		return Database{}, err
	}
	app, err := s.dsn(url.UserPassword(appRoleName, appRolePasswd), name)
	if err != nil {
		return Database{}, err
	}
	return Database{Name: name, OwnerDSN: owner, AppDSN: app}, nil
}

// dropAfter drops the database, then the roles named after it, when t ends.
func (s *Server) dropAfter(t testing.TB, name string) {
	t.Cleanup(func() { s.drop(t, name) })
}

// drop does the same at once; a failure fails t.
func (s *Server) drop(t testing.TB, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	err := s.admin(ctx, func(db pgtestdb.DBTX) error { return dropClone(ctx, db, name) })
	if err != nil {
		t.Errorf("pgtest.Server: %v", err)
		return
	}
	s.mu.Lock()
	delete(s.clones, name)
	s.mu.Unlock()
}

// start connects once.
func (s *Server) start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		return nil
	}
	s.url = cmp.Or(s.url, os.Getenv(ServerURLEnv), defaultServerURL)
	id := make([]byte, 6)
	if _, err := rand.Read(id); err != nil {
		return fmt.Errorf("run id: %w", err)
	}
	run := hex.EncodeToString(id)
	conn, err := pgx.Connect(ctx, s.url)
	if err != nil {
		return fmt.Errorf("the test server is not reachable (run `task testdb:up`, or check %s): %w", ServerURLEnv, err)
	}
	if err := queries(conn).LockSession(ctx, pgtestdb.LockSessionParams{Class: lockRun, Key: run}); err != nil {
		return errors.Join(fmt.Errorf("run lock: %w", err), conn.Close(ctx))
	}
	s.conn, s.run, s.clones = conn, run, map[string]bool{}
	return nil
}

// sweepClones drops the databases and roles of runs that died before they could: those whose run lock
// is free.
func (s *Server) sweepClones(ctx context.Context, conn *pgx.Conn) error {
	databases, err := databaseNames(ctx, conn, s.clonePrefix())
	if err != nil {
		return err
	}
	if err := s.sweep(ctx, conn, databases, dropDatabase); err != nil {
		return err
	}
	roles, err := roleNames(ctx, conn, s.clonePrefix())
	if err != nil {
		return err
	}
	return s.sweep(ctx, conn, roles, dropRole)
}

func (s *Server) sweep(ctx context.Context, conn *pgx.Conn, names []string, drop func(context.Context, pgtestdb.DBTX, string) error) error {
	for _, name := range names {
		run, _, found := strings.Cut(strings.TrimPrefix(name, s.clonePrefix()), "_")
		if !found || run == s.run { // a session's own lock never refuses it
			continue
		}
		if err := ifFree(ctx, conn, lockRun, run, func() error { return drop(ctx, conn, name) }); err != nil {
			return err
		}
	}
	return nil
}

// ifFree does work while holding the advisory lock (class, key), or nothing if another session has it.
func ifFree(ctx context.Context, conn *pgx.Conn, class int32, key string, work func() error) error {
	q := queries(conn)
	got, err := q.TryLockSession(ctx, pgtestdb.TryLockSessionParams{Class: class, Key: key})
	if err != nil {
		return fmt.Errorf("try lock: %w", err)
	}
	if !got {
		return nil
	}
	err = work()
	unlockErr := q.UnlockSession(ctx, pgtestdb.UnlockSessionParams{Class: class, Key: key})
	return errors.Join(err, unlockErr)
}

func databaseNames(ctx context.Context, conn *pgx.Conn, prefix string) ([]string, error) {
	names, err := queries(conn).ListDatabaseNames(ctx, prefix)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	return names, nil
}

func roleNames(ctx context.Context, db pgtestdb.DBTX, prefix string) ([]string, error) {
	names, err := queries(db).ListRoleNames(ctx, prefix)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	return names, nil
}

func dropRole(ctx context.Context, db pgtestdb.DBTX, name string) error {
	if err := typed(db, phName, quoteName(name)).DropRole(ctx); err != nil {
		return fmt.Errorf("drop role %s: %w", name, err)
	}
	return nil
}

// dropClone drops a test database, then the roles named after it.
func dropClone(ctx context.Context, db pgtestdb.DBTX, name string) error {
	if err := dropDatabase(ctx, db, name); err != nil {
		return err
	}
	roles, err := roleNames(ctx, db, name+"_")
	if err != nil {
		return err
	}
	for _, role := range roles {
		if err := dropRole(ctx, db, role); err != nil {
			return err
		}
	}
	return nil
}

func dropDatabase(ctx context.Context, db pgtestdb.DBTX, name string) error {
	if err := typed(db, phName, quoteName(name)).DropDatabaseForce(ctx); err != nil {
		return fmt.Errorf("drop %s: %w", name, err)
	}
	return nil
}

// admin runs work on the server's maintenance database, on a connection of its own.
func (s *Server) admin(ctx context.Context, work func(db pgtestdb.DBTX) error) error {
	conn, err := pgx.Connect(ctx, s.url)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	return work(conn)
}

// dsn is the server URL pointed at database, as user (nil = the owner the server URL names).
func (s *Server) dsn(user *url.Userinfo, database string) (string, error) {
	u, err := url.Parse(s.url)
	if err != nil {
		// url.Error quotes the URL, password and all.
		return "", errors.New("the test server URL does not parse")
	}
	if user != nil {
		u.User = user
	}
	u.Path = "/" + database
	return u.String(), nil
}

var (
	sharedOnce   sync.Once
	sharedServer *Server
)

// Shared returns the one [Server] of this test binary, the same on every call: a TestMain and a
// harness package that both need the server must not each boot their own.
func Shared() *Server {
	sharedOnce.Do(func() { sharedServer = NewServer() })
	return sharedServer
}
