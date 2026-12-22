//go:build integration

// arch-test:raw-sql-reason — the harness is under test: database names, roles and grants are read from the server itself.

package pgtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

func queryOne[T any](ctx context.Context, t *testing.T, dsn, sql string, args ...any) T {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var v T
	if err := conn.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

// One server, one database per test: each is migrated, carries production's grants, is invisible to
// its siblings and is gone when its test ends.
func TestServer_GivesEachTestItsOwnMigratedDatabase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	srv := pgtest.NewServer()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	keeper := srv.Database(t)

	var gone string
	t.Run("a clone", func(t *testing.T) { // arch-test:serial — the check after it needs the clone already dropped
		db := srv.Database(t)
		gone = db.Name
		if db.Name == keeper.Name {
			t.Fatalf("two tests share database %s", db.Name)
		}
		queryOne[int](ctx, t, db.OwnerDSN, `SELECT count(*) FROM goose_db_version WHERE version_id > 0 HAVING count(*) > 100`)
		if !queryOne[bool](ctx, t, db.AppDSN, `SELECT has_table_privilege('identity.persons', 'SELECT, INSERT, UPDATE, DELETE')`) {
			t.Fatal("the clone lacks the application role's grants")
		}
		if got := queryOne[string](ctx, t, db.AppDSN, `SELECT current_user || '@' || current_database()`); got != "leadkart_app@"+db.Name {
			t.Fatalf("app connection is %s", got)
		}
		conn, err := pgx.Connect(ctx, db.OwnerDSN) // left open: the drop must not wait for it
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		if _, err := conn.Exec(ctx, `CREATE TABLE public.only_here (id int)`); err != nil {
			t.Fatalf("create: %v", err)
		}
		if queryOne[bool](ctx, t, keeper.OwnerDSN, `SELECT to_regclass('public.only_here') IS NOT NULL`) {
			t.Fatal("a sibling database sees this test's table")
		}
	})
	if queryOne[bool](ctx, t, keeper.OwnerDSN, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, gone) {
		t.Fatalf("database %s outlived its test", gone)
	}
}

// Migration tests start from an empty database; the roles they make are cluster-wide, so they go
// with the database or the next test would not start as on a fresh server.
func TestServer_EmptyDatabaseTakesItsRolesWithIt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	srv := pgtest.NewThrowawayServer()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	keeper := srv.EmptyDatabase(t)

	t.Run("makes a role", func(t *testing.T) { // arch-test:serial — the check after it needs the database already dropped
		db := srv.EmptyDatabase(t, "leadkart_app")
		if queryOne[bool](ctx, t, db.OwnerDSN, `SELECT to_regnamespace('identity') IS NOT NULL`) {
			t.Fatal("the database is not empty")
		}
		conn, err := pgx.Connect(ctx, db.OwnerDSN)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, `CREATE ROLE leadkart_app; GRANT CREATE ON SCHEMA public TO leadkart_app`); err != nil {
			t.Fatalf("role: %v", err)
		}
	})
	if queryOne[bool](ctx, t, keeper.OwnerDSN, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app')`) {
		t.Fatal("the role outlived its test")
	}
}
