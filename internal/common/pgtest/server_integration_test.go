//go:build integration

package pgtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
)

// queryOne connects to dsn and runs one generated pgtestdb read on it.
func queryOne[T any](ctx context.Context, t *testing.T, dsn string, read func(*pgtestdb.Queries, context.Context) (T, error)) T {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	v, err := read(pgtestdb.New(conn), ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return v
}

// databaseExists asks the server behind dsn whether a database of that name is there.
func databaseExists(ctx context.Context, t *testing.T, dsn, name string) bool {
	t.Helper()
	return queryOne(ctx, t, dsn, func(q *pgtestdb.Queries, ctx context.Context) (bool, error) { return q.DatabaseExists(ctx, name) })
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
		queryOne(ctx, t, db.OwnerDSN, (*pgtestdb.Queries).GooseMigrationsApplied)
		if !queryOne(ctx, t, db.AppDSN, (*pgtestdb.Queries).AppRoleHasPersonsGrants) {
			t.Fatal("the clone lacks the application role's grants")
		}
		if got := queryOne(ctx, t, db.AppDSN, (*pgtestdb.Queries).CurrentUserAtDatabase); got != "leadkart_app@"+db.Name {
			t.Fatalf("app connection is %s", got)
		}
		conn, err := pgx.Connect(ctx, db.OwnerDSN) // left open: the drop must not wait for it
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		runFixture(t, conn, "only_here")
		if queryOne(ctx, t, keeper.OwnerDSN, (*pgtestdb.Queries).OnlyHereExists) {
			t.Fatal("a sibling database sees this test's table")
		}
	})
	if databaseExists(ctx, t, keeper.OwnerDSN, gone) {
		t.Fatalf("database %s outlived its test", gone)
	}
}

// Migration tests start from an empty database. Roles are server-wide, so one a test makes is named
// after its database and goes with it.
func TestServer_EmptyDatabaseTakesItsRolesWithIt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	srv := pgtest.NewServer()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	keeper := srv.EmptyDatabase(t)

	var role string
	t.Run("makes a role", func(t *testing.T) { // arch-test:serial — the check after it needs the database already dropped
		db := srv.EmptyDatabase(t)
		if queryOne(ctx, t, db.OwnerDSN, (*pgtestdb.Queries).IdentitySchemaExists) {
			t.Fatal("the database is not empty")
		}
		role = db.Name + "_role"
		if err := pgtest.CreateRole(ctx, db.OwnerDSN, role); err != nil {
			t.Fatalf("create role: %v", err)
		}
	})
	left := queryOne(ctx, t, keeper.OwnerDSN, func(q *pgtestdb.Queries, ctx context.Context) (bool, error) { return q.RoleExists(ctx, role) })
	if left {
		t.Fatalf("role %s outlived its test", role)
	}
}
