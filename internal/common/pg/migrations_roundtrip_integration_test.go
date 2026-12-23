//go:build integration

package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
)

// TestMigrations_UpDownToZeroUp: every migration's Down runs, newest first, down to an empty
// database, and the whole set applies again. The Down of crm_reminders used to drop the
// constraint its own table's foreign key depends on before dropping the table.
func TestMigrations_UpDownToZeroUp(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := goose.DownToContext(ctx, db, dir, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	assertNoApplicationObjects(ctx, t, dsn)
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// assertNoApplicationObjects fails when anything a migration creates is left after down to 0:
// a relation (table, view, sequence, index), a type or a function in a schema that is not a
// system schema. goose's own version table and objects an extension owns are ignored.
func assertNoApplicationObjects(ctx context.Context, t *testing.T, dsn string) {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	objects, err := stddb.New(conn).ListApplicationObjects(ctx)
	if err != nil {
		t.Fatalf("list leftovers: %v", err)
	}
	var left []string
	for _, o := range objects {
		left = append(left, o.Kind+" "+o.Name)
	}
	if len(left) > 0 {
		t.Fatalf("down to 0 left %d application object(s) behind: %v", len(left), left)
	}
}
