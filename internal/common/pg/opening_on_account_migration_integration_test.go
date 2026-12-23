//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to put rows
// under a Down that must refuse them, and raw updates the only way to reach the trigger behind the domain.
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

const (
	openingBillNumberFill  = 20261214210002
	openingOnAccount       = 20261214210001
	beforeOpeningOnAccount = 20261213100001
)

// openingMigrationDB migrates a fresh database up to version and answers it.
func openingMigrationDB(t *testing.T, version int64) (context.Context, *sql.DB, string) {
	t.Helper()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	t.Cleanup(cancel)
	dir := migrationsDir(t)
	if err := goose.UpToContext(ctx, db, dir, version); err != nil {
		t.Fatalf("up: %v", err)
	}
	return ctx, db, dir
}

// openingRow is one opening entry: table, kind, number and open amount; the rest is fixed and valid.
type openingRow struct {
	table, kind, number string
	open                int64
}

// insertOpening posts row with its own id, which it answers. The rows' parents (customer, supplier,
// membership) are not the point: session_replication_role = replica skips the foreign keys.
func insertOpening(ctx context.Context, t *testing.T, db *sql.DB, row openingRow) string {
	t.Helper()
	id, at, due, terms := uuid.NewString(), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), "2026-12-01", 30
	if row.kind == "on_account" {
		due, terms = "2026-11-01", 0
	}
	q := `INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days,
		open_paise, import_id, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, $4, $5, '2026-11-01', $6, $7, $8, $9, $10, $11)`
	if row.table == "purchase.opening_payables" {
		q = `INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days,
			open_paise, outstanding_paise, import_id, created_at, updated_at, created_by_membership_id)
			VALUES ($1, $2, $3, $4, $5, '2026-11-01', $6, $7, $8, $8, $9, $10, $10, $11)`
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatalf("replica: %v (rollback: %v)", err, tx.Rollback())
	}
	if _, err := tx.ExecContext(ctx, q, id, uuid.NewString(), uuid.NewString(), row.kind, row.number, due, terms, row.open,
		uuid.NewString(), at, uuid.NewString()); err != nil {
		t.Fatalf("insert %+v: %v (rollback: %v)", row, err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id
}

// Lane OA (owner 2026-12-14): the opening tables take an on-account entry and a bill without a number. The
// Down refuses while any of the four is held, in either table (it would break the restored CHECKs and
// index: a rollback never destroys business records), runs once none is, and the Up applies again.
func TestMigration_OpeningOnAccountDownRefusesWhatItWouldBreak(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, openingOnAccount)

	for _, row := range []openingRow{
		{table: "orders.opening_receivables", kind: "on_account", open: -10000},
		{table: "orders.opening_receivables", kind: "bill", open: 10000},
		{table: "purchase.opening_payables", kind: "on_account", open: -10000},
		{table: "purchase.opening_payables", kind: "bill", open: 10000},
	} {
		insertOpening(ctx, t, db, row)
		err := goose.DownToContext(ctx, db, dir, beforeOpeningOnAccount)
		if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") { // the guard's RAISE, not a broken CHECK
			t.Fatalf("down while %s holds a %s without a number: %v, want the Down refused", row.table, row.kind, err)
		}
		exec(ctx, t, db, `DELETE FROM `+row.table)
	}
	if err := goose.DownToContext(ctx, db, dir, beforeOpeningOnAccount); err != nil {
		t.Fatalf("down once none is held: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, openingOnAccount); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// Lane OA round 1: a bill's missing number is filled once, in the product. The trigger behind the domain
// refuses every other change of an opening receivable, and every change of an opening payable but its
// settlement and that fill: a number already set is imported history.
func TestMigration_OpeningBillNumberIsFilledOnly(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, openingBillNumberFill)

	refused := func(what, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err == nil || !strings.Contains(err.Error(), "SQLSTATE 23514") {
			t.Errorf("%s: %v, want the trigger's refusal (23514)", what, err)
		}
	}

	bill := insertOpening(ctx, t, db, openingRow{table: "orders.opening_receivables", kind: "bill", open: 10000})
	refused("a receivable's amount with the fill", `UPDATE orders.opening_receivables SET number = 'INV-1', open_paise = 1 WHERE id = $1`, bill)
	refused("a receivable's empty number kept empty", `UPDATE orders.opening_receivables SET number = '' WHERE id = $1`, bill)
	exec(ctx, t, db, `UPDATE orders.opening_receivables SET number = 'INV-1' WHERE id = $1`, bill)
	refused("a receivable's number already set", `UPDATE orders.opening_receivables SET number = 'INV-2' WHERE id = $1`, bill)
	onAccount := insertOpening(ctx, t, db, openingRow{table: "orders.opening_receivables", kind: "on_account", open: -10000})
	refused("an on-account receipt's number", `UPDATE orders.opening_receivables SET number = 'R-1' WHERE id = $1`, onAccount)
	difference := insertOpening(ctx, t, db, openingRow{table: "orders.opening_receivables", kind: "difference", open: 10000})
	refused("a difference", `UPDATE orders.opening_receivables SET open_paise = 2 WHERE id = $1`, difference)

	payable := insertOpening(ctx, t, db, openingRow{table: "purchase.opening_payables", kind: "bill", open: 10000})
	exec(ctx, t, db, `UPDATE purchase.opening_payables SET paid_paise = 4000, outstanding_paise = 6000, version = version + 1,
		updated_at = updated_at + interval '1 minute' WHERE id = $1`, payable)
	refused("a payable's imported amount", `UPDATE purchase.opening_payables SET open_paise = 1 WHERE id = $1`, payable)
	exec(ctx, t, db, `UPDATE purchase.opening_payables SET number = 'B-1', version = version + 1 WHERE id = $1`, payable)
	refused("a payable's number already set", `UPDATE purchase.opening_payables SET number = 'B-2' WHERE id = $1`, payable)
	paidOnAccount := insertOpening(ctx, t, db, openingRow{table: "purchase.opening_payables", kind: "on_account", open: -10000})
	refused("an on-account payment's number", `UPDATE purchase.opening_payables SET number = 'P-1' WHERE id = $1`, paidOnAccount)

	if err := goose.DownToContext(ctx, db, dir, openingOnAccount); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, openingBillNumberFill); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
