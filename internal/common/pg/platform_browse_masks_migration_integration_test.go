//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: the catalogue is the only place the dropped indexes and the
// new columns can be read from.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const (
	browseMasksMigration     = 20261226010005
	browseMasksMigrationPrev = 20261226010004
)

var browseMasksDroppedIndexes = []string{"idx_pl_verified_keyset", "idx_pl_state_city", "idx_pl_district_pincode", "idx_pl_business", "idx_pl_compliance", "idx_pl_tier"}

// The browse migration adds the two masked columns and drops the six indexes no browse statement reads; its Down puts the
// indexes back and removes the columns, and the Up runs again.
func TestMigration_BrowseMasksAddsColumnsAndDropsUnusedIndexes(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	indexes := func() int {
		n := 0
		for _, name := range browseMasksDroppedIndexes {
			n += count(`SELECT count(*) FROM pg_indexes WHERE schemaname = 'platform' AND indexname = $1`, name)
		}
		return n
	}
	columns := func() int {
		return count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'platform' AND table_name = 'platform_leads' AND column_name IN ('masked_name', 'masked_pincode')`)
	}
	if err := goose.UpToContext(ctx, db, dir, browseMasksMigrationPrev); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	if got := indexes(); got != len(browseMasksDroppedIndexes) || columns() != 0 {
		t.Fatalf("before: %d of the indexes, %d columns; want all the indexes and no columns", got, columns())
	}
	if err := goose.UpToContext(ctx, db, dir, browseMasksMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := indexes(); got != 0 || columns() != 2 {
		t.Errorf("after the up: %d of the indexes, %d columns; want none of the indexes and both columns", got, columns())
	}
	if err := goose.DownToContext(ctx, db, dir, browseMasksMigrationPrev); err != nil {
		t.Fatalf("down: %v", err)
	}
	if got := indexes(); got != len(browseMasksDroppedIndexes) || columns() != 0 {
		t.Errorf("after the down: %d of the indexes, %d columns; want all the indexes and no columns", got, columns())
	}
	if err := goose.UpToContext(ctx, db, dir, browseMasksMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
