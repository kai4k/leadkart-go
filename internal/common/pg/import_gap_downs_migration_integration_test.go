//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to put the
// gap rows under the Downs that must refuse them.
package pg_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// beforeImportGaps is the last migration before lane LN's three (a row that only lacks data lands).
const beforeImportGaps = 20261214210004

// Review M-4: lane LN's Downs never invent a value nor drop one an admin has yet to fill. Newest first,
// each refuses while a row still has its gap (a batch waiting for its opening stock, a supplier without
// a state, a batch without a number) and keeps the row; once the gap is filled the Down runs, and the
// set applies again.
func TestMigrations_ImportGapDownsRefuseWhileAGapIsOpen(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up: %v", err)
	}

	tenantID, at := uuid.NewString(), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	numberless, pending, stateless := uuid.NewString(), uuid.NewString(), uuid.NewString()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// replica: the batches' product is not the point; the foreign keys are skipped
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SET LOCAL session_replication_role = replica`, nil},
		{`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, quantity_on_hand, created_at, updated_at, created_by_membership_id)
			VALUES ($1, $2, $3, NULL, 0, $4, $4, $5)`, []any{numberless, uuid.NewString(), tenantID, at, uuid.NewString()}},
		{`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, opening_stock_pending, quantity_on_hand, created_at, updated_at, created_by_membership_id)
			VALUES ($1, $2, $3, 'NB-1', '196.9', 0, $4, $4, $5)`, []any{pending, uuid.NewString(), tenantID, at, uuid.NewString()}},
		{`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, created_at, updated_at, created_by_membership_id)
			VALUES ($1, $2, 'Quiet Cartons', 'packing', '', $3, $3, $4)`, []any{stateless, tenantID, at, uuid.NewString()}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("exec %.60s: %v (rollback: %v)", q.sql, err, tx.Rollback())
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	for _, gap := range []struct{ refusal, keep, fill string }{
		{"20261214300003 down: a batch still waits for its opening stock", `SELECT count(*) FROM inventory.batches WHERE opening_stock_pending IS NOT NULL`,
			`UPDATE inventory.batches SET opening_stock_pending = NULL`},
		{"20261214300002 down: a supplier has no state", `SELECT count(*) FROM purchase.suppliers WHERE state_code = ''`,
			`UPDATE purchase.suppliers SET state_code = '27'`},
		{"20261214300001 down: a batch has no batch number", `SELECT count(*) FROM inventory.batches WHERE batch_number IS NULL`,
			`UPDATE inventory.batches SET batch_number = 'NB-SET' WHERE batch_number IS NULL`},
	} {
		err := goose.DownToContext(ctx, db, dir, beforeImportGaps)
		// the raised error, not the statement text goose quotes beside it (which holds the same words)
		if err == nil || !strings.Contains(err.Error(), "ERROR: migration "+gap.refusal) {
			t.Fatalf("down while %q: %v, want the Down refused", gap.refusal, err)
		}
		var n int
		if err := db.QueryRowContext(ctx, gap.keep).Scan(&n); err != nil || n != 1 {
			t.Fatalf("after the refused Down (%s): %d rows, %v; want the row kept with its gap", gap.refusal, n, err)
		}
		exec(ctx, t, db, gap.fill)
	}
	if err := goose.DownToContext(ctx, db, dir, beforeImportGaps); err != nil {
		t.Fatalf("down once every gap is filled: %v", err)
	}
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
