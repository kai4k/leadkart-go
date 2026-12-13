//go:build integration

// arch-test:raw-sql-justified — goose migration test: reads the catalogue to prove the shape of the guard table across the migration's Down and Up.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const purchaseDocumentStatesMigration = 20261212090005

// TestMigration_PurchaseDocumentStates_ReceiptKeys (X4E-5 round 2): after the Up, purchase.goods_receipt_keys has a
// primary key (tenant, receipt, line) and the live-key partial unique index is the duplicate guard; Down restores
// the old primary key and drops the column, and Up again is clean.
func TestMigration_PurchaseDocumentStates_ReceiptKeys(t *testing.T) {
	dsn := startPostgres(t)
	db, err := goose.OpenDBWithDriver("pgx", dsn)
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

	if err := goose.UpToContext(ctx, db, dir, purchaseDocumentStatesMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := keyColumns(ctx, t, db); got != "tenant_id,goods_receipt_id,line_key" {
		t.Fatalf("primary key after up = %q, want tenant_id,goods_receipt_id,line_key", got)
	}
	var live string
	if err := db.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'purchase' AND indexname = 'uq_purchase_grn_keys_live'`).Scan(&live); err != nil {
		t.Fatalf("the live-key guard index is missing: %v", err)
	}

	if err := goose.DownToContext(ctx, db, dir, purchaseDocumentStatesMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if got := keyColumns(ctx, t, db); got != "tenant_id,supplier_id,ref_key,line_key" {
		t.Fatalf("primary key after down = %q, want the original (tenant_id,supplier_id,ref_key,line_key)", got)
	}
	if err := goose.UpToContext(ctx, db, dir, purchaseDocumentStatesMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := keyColumns(ctx, t, db); got != "tenant_id,goods_receipt_id,line_key" {
		t.Fatalf("primary key after up again = %q", got)
	}
}

// keyColumns lists the primary key columns of purchase.goods_receipt_keys in key order ("" when it has none).
func keyColumns(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	var cols sql.NullString
	err := db.QueryRowContext(ctx, `SELECT string_agg(a.attname, ',' ORDER BY k.ord)
		FROM pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		WHERE c.conrelid = 'purchase.goods_receipt_keys'::regclass AND c.contype = 'p'`).Scan(&cols)
	if err != nil {
		t.Fatalf("read the primary key: %v", err)
	}
	return cols.String
}
