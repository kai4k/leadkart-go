//go:build integration

package pg_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	testsupport "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// Every unique index of a soft-deletable table leaves deleted rows out (ADR 0027), asked of the schema every migration
// leaves: an index added later, or a column dropped later, counts.
func TestSchema_UniqueIndexesOfSoftDeletableTablesSkipDeletedRows(t *testing.T) {
	t.Parallel()
	dsn := emptyDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	if err := goose.UpContext(ctx, db, migrationsDir(t)); err != nil {
		t.Fatalf("up: %v", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(t.Context())) })
	q := testsupport.New(conn)
	blocking := func() []string {
		t.Helper()
		out, err := q.UniqueIndexesCountingDeletedRows(ctx)
		if err != nil {
			t.Fatalf("catalog: %v", err)
		}
		return out
	}

	if got := blocking(); len(got) > 0 {
		t.Errorf("unique indexes that count deleted rows, want `WHERE NOT is_deleted`: %v", got)
	}

	// The planted violation: a later, separate statement adds a plain unique index, and a table constraint.
	if err := q.PlantSoftDeleteViolation(ctx); err != nil {
		t.Fatalf("plant: %v", err)
	}
	got := blocking()
	for _, want := range []string{"public.planted_code_key", "public.planted_name"} {
		if !slices.Contains(got, want) {
			t.Errorf("planted %s not reported: %v", want, got)
		}
	}
	if slices.Contains(got, "public.planted_live_name") {
		t.Errorf("partial index reported: %v", got)
	}
}
