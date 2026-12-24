//go:build integration

// server.go: one Postgres server, one database per test. Tests that need a database to themselves
// (platform-wide counts, outbox draining, schema changes) get one without paying a container boot and
// a full migration run each.
//
// The server is the permanent one of docker/compose.testdb.yml (`task testdb:up`), or the one
// [ServerURLEnv] names; its migrated template outlives the run (template.go). Only
// [NewThrowawayServer] boots a container, for tests that change what a whole server shares.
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
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
)

const (
	// ServerURLEnv names the permanent test server, as a URL of its maintenance database.
	ServerURLEnv = "LK_TEST_DATABASE_URL"
	// defaultServerURL is docker/compose.testdb.yml's server, used when [ServerURLEnv] is unset.
	defaultServerURL = "postgres://" + ownerRole + ":" + ownerPasswdLit + "@127.0.0.1:5433/" + dbName + "?sslmode=disable"
	// maxConnections covers parallel tests, each with its own pool, on the one server.
	maxConnections = "max_connections=500"
	// serverWorkLimit bounds one boot, template build, create or drop.
	serverWorkLimit = 3 * time.Minute
	// clonePrefix starts the name of every test database: clonePrefix, run id, "_", number.
	clonePrefix = "lk_c_"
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

	fromEnv    bool // take url from ServerURLEnv on first use
	permanent  bool // the server is not this process's: it outlives the run
	url        string
	migrations string // "" = the repository's

	container *postgres.PostgresContainer
	conn      *pgx.Conn // holds the run's advisory locks
	run       string
	template  string
	seq       int
	clones    map[string]bool // not yet dropped
}

// NewServer returns the permanent test server: the one the environment names, or the default one.
func NewServer() *Server { return &Server{fromEnv: true} }

// NewThrowawayServer returns a container of this binary's own whatever the environment says: for
// tests that change roles or server settings, which every database on a server shares.
func NewThrowawayServer() *Server { return &Server{} }

// NewServerAt returns the permanent server at serverURL, with templates built from migrationsDir.
func NewServerAt(serverURL, migrationsDir string) *Server {
	return &Server{url: serverURL, permanent: true, migrations: migrationsDir}
}

// RunMain runs the package's tests and then lets the server go. The caller passes the result to
// os.Exit.
func (s *Server) RunMain(m *testing.M) int {
	code := m.Run()
	if err := s.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest.Server: %v\n", err)
	}
	return code
}

// Close drops the run's remaining databases and terminates the container, if one was started.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	var errs []error
	if s.conn != nil {
		if s.permanent { // a container of our own takes its databases with it
			for name := range s.clones {
				errs = append(errs, dropDatabase(ctx, s.conn, name))
			}
		}
		errs = append(errs, s.conn.Close(ctx))
	}
	if s.container != nil {
		errs = append(errs, terminate(s.container))
	}
	s.conn, s.container, s.clones, s.template = nil, nil, nil, ""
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
	s.dropAfter(t, db.Name, nil)
	return db
}

// EmptyDatabase creates a database with nothing in it, for a test that runs the migrations itself,
// and drops it when t ends. Such a test creates roles, which belong to the whole server, so only a
// [NewThrowawayServer] hands one out. Name the roles the test creates:
// they are dropped after the database, and the next test starts as on a fresh server. Do not mix
// with [Server.Database] on one server: the template's grants keep leadkart_app alive.
func (s *Server) EmptyDatabase(t testing.TB, roles ...string) Database {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	if err := s.startOwn(ctx); err != nil {
		t.Fatalf("pgtest.Server: %v", err)
	}
	db, err := s.create(ctx, "")
	if err != nil {
		t.Fatalf("pgtest.Server: %v", err)
	}
	s.dropAfter(t, db.Name, roles)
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
	name := clonePrefix + s.run + "_" + strconv.Itoa(s.seq)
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

// dropAfter drops the database, then the roles, when t ends.
func (s *Server) dropAfter(t testing.TB, name string, roles []string) {
	t.Cleanup(func() { s.drop(t, name, roles...) })
}

// drop drops the database, then the roles, at once; a failure fails t.
func (s *Server) drop(t testing.TB, name string, roles ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), serverWorkLimit)
	defer cancel()
	err := s.admin(ctx, func(db pgtestdb.DBTX) error {
		// FORCE ends whatever connection the test left open.
		if err := dropDatabase(ctx, db, name); err != nil {
			return err
		}
		for _, role := range roles {
			if err := typed(db, phName, quoteName(role)).DropRole(ctx); err != nil {
				return fmt.Errorf("drop role %s: %w", role, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Errorf("pgtest.Server: %v", err)
		return
	}
	s.mu.Lock()
	delete(s.clones, name)
	s.mu.Unlock()
}

// startOwn starts a server whose roles the caller may change.
func (s *Server) startOwn(ctx context.Context) error {
	if err := s.start(ctx); err != nil {
		return err
	}
	if s.permanent {
		return fmt.Errorf("NewServer is a shared server (%s): use NewThrowawayServer for a test that changes roles or settings", ServerURLEnv)
	}
	return nil
}

// start connects once: to the permanent server, or to the container a throwaway server boots.
func (s *Server) start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		return nil
	}
	if s.fromEnv {
		s.url, s.permanent = cmp.Or(os.Getenv(ServerURLEnv), defaultServerURL), true
	}
	if !s.permanent && s.container == nil {
		// No autovacuum: see setupContainer.
		c, err := startPostgres(ctx, "-c", maxConnections, "-c", "autovacuum=off")
		if err != nil {
			return err
		}
		u, err := c.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			return errors.Join(fmt.Errorf("connection string: %w", err), terminate(c))
		}
		s.container, s.url = c, u
	}
	id := make([]byte, 6)
	if _, err := rand.Read(id); err != nil {
		return fmt.Errorf("run id: %w", err)
	}
	run := hex.EncodeToString(id)
	conn, err := pgx.Connect(ctx, s.url)
	if err != nil {
		if s.permanent {
			return fmt.Errorf("the test server is not reachable (run `task testdb:up`, or check %s): %w", ServerURLEnv, err)
		}
		return fmt.Errorf("connect: %w", err)
	}
	if err := queries(conn).LockSession(ctx, pgtestdb.LockSessionParams{Class: lockRun, Key: run}); err != nil {
		return errors.Join(fmt.Errorf("run lock: %w", err), conn.Close(ctx))
	}
	s.conn, s.run, s.clones = conn, run, map[string]bool{}
	return nil
}

// sweepClones drops the databases of runs that died before they could: those whose run lock is free.
func (s *Server) sweepClones(ctx context.Context, conn *pgx.Conn) error {
	names, err := databaseNames(ctx, conn, clonePrefix)
	if err != nil {
		return err
	}
	for _, name := range names {
		run, _, found := strings.Cut(strings.TrimPrefix(name, clonePrefix), "_")
		if !found || run == s.run { // a session's own lock never refuses it
			continue
		}
		err := ifFree(ctx, conn, lockRun, run, func() error { return dropDatabase(ctx, conn, name) })
		if err != nil {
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
