//go:build integration

// arch-test:no-timeout-needed — every call uses a context bounded in openingMigrationDB against a per-test container whose
// startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: the catalogue is the only place the dropped function and
// index can be looked for.
package pg_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
)

const (
	ordersDropOpeningCover       = 20261217010014
	beforeOrdersDropOpeningCover = 20261217010013
)

// openingCoverInCatalogue answers whether orders.opening_cover(uuid, uuid) and idx_orders_receivables_openings exist.
func openingCoverInCatalogue(ctx context.Context, t *testing.T, db *sql.DB) (function, index bool) {
	t.Helper()
	if err := db.QueryRowContext(ctx, `SELECT to_regprocedure('orders.opening_cover(uuid,uuid)') IS NOT NULL,
		to_regclass('orders.idx_orders_receivables_openings') IS NOT NULL`).Scan(&function, &index); err != nil {
		t.Fatalf("catalogue: %v", err)
	}
	return function, index
}

// Plan 2 Task 11: every receivables reader reads the stored settlement, so the read-side cover of opening bills
// (orders.opening_cover) and the index only it read are dropped (migration 20261217010014); the Down puts both back.
func TestOpeningCoverIsGone(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, ordersDropOpeningCover)
	if function, index := openingCoverInCatalogue(ctx, t, db); function || index {
		t.Fatalf("after the Up: opening_cover present = %v, idx_orders_receivables_openings present = %v; want both gone", function, index)
	}
	if err := goose.DownToContext(ctx, db, dir, beforeOrdersDropOpeningCover); err != nil {
		t.Fatalf("down: %v", err)
	}
	if function, index := openingCoverInCatalogue(ctx, t, db); !function || !index {
		t.Fatalf("after the Down: opening_cover present = %v, idx_orders_receivables_openings present = %v; want both back", function, index)
	}
	if err := goose.UpToContext(ctx, db, dir, ordersDropOpeningCover); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if function, index := openingCoverInCatalogue(ctx, t, db); function || index {
		t.Fatalf("after the Up again: opening_cover present = %v, idx present = %v; want both gone", function, index)
	}
}
