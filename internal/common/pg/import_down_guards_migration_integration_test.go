//go:build integration

// arch-test:raw-sql-justified — goose schema-migration test: raw inserts are the only way to put rows
// under a Down that must refuse them.
package pg_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// beforePerCompanyLogin is the last migration before 20261209000001 (per-company logins), the oldest
// guarded Down.
const beforePerCompanyLogin = 20261208000001

// Final review I2: a Down never destroys business records. The Downs that drop the opening balances,
// the import ledger and inbox, and the per-company logins refuse while their table holds a row, newest
// first; each runs once its table is empty, and the whole set applies again.
func TestMigrations_ADownRefusesWhileItsTableHoldsRows(t *testing.T) {
	dsn := startPostgres(t)
	db, err := goose.OpenDBWithDriver("pgx", dsn)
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

	tenantID, at := uuid.NewString(), time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// replica: the rows' parents (supplier, membership) are not the point; the foreign keys are skipped
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SET LOCAL session_replication_role = replica`, nil},
		{`INSERT INTO identity.membership_logins (membership_id, security_stamp, updated_at) VALUES ($1, $2, $3)`,
			[]any{uuid.NewString(), uuid.NewString(), at}},
		{`INSERT INTO imports.source_keys (tenant_id, kind, source_key, record_id, import_id, created_at, created_by_membership_id)
			VALUES ($1, 'suppliers', 'S-1', $2, $3, $4, $5)`, []any{tenantID, uuid.NewString(), uuid.NewString(), at, uuid.NewString()}},
		{`INSERT INTO imports.inbox_rows (id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons,
			status, created_by_membership_id, created_at, updated_at)
			VALUES ($1, $2, $3, $3, 'suppliers', 'S-2', decode(repeat('ab', 32), 'hex'), '{}', '[{"code":"required"}]', 'open', $4, $5, $5)`,
			[]any{uuid.NewString(), tenantID, uuid.NewString(), uuid.NewString(), at}},
		{`INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days,
			open_paise, import_id, created_at, created_by_membership_id)
			VALUES ($1, $2, $3, 'bill', 'INV-1', '2026-11-01', '2026-12-01', 30, 10000, $4, $5, $6)`,
			[]any{uuid.NewString(), tenantID, uuid.NewString(), uuid.NewString(), at, uuid.NewString()}},
		{`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days,
			open_paise, outstanding_paise, import_id, created_at, updated_at, created_by_membership_id)
			VALUES ($1, $2, $3, 'bill', 'B-1', '2026-11-01', '2026-12-01', 30, 10000, 10000, $4, $5, $5, $6)`,
			[]any{uuid.NewString(), tenantID, uuid.NewString(), uuid.NewString(), at, uuid.NewString()}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("exec %.60s: %v (rollback: %v)", q.sql, err, tx.Rollback())
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// newest Down first: each guarded table stops the rollback until it is empty
	for _, table := range []string{"purchase.opening_payables", "orders.opening_receivables", "imports.inbox_rows", "imports.source_keys", "identity.membership_logins"} {
		err := goose.DownToContext(ctx, db, dir, beforePerCompanyLogin)
		if err == nil || !strings.Contains(err.Error(), table+" holds rows") {
			t.Fatalf("down while %s holds a row: %v, want the Down refused naming it", table, err)
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s after the refused Down: %d rows, %v; want its row kept", table, n, err)
		}
		exec(ctx, t, db, `DELETE FROM `+table)
	}
	if err := goose.DownToContext(ctx, db, dir, beforePerCompanyLogin); err != nil {
		t.Fatalf("down once every guarded table is empty: %v", err)
	}
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
