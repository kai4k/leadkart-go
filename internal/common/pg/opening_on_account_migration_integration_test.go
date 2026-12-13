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

const (
	openingOnAccount       = 20261214010001
	beforeOpeningOnAccount = 20261213100001
)

// Lane OA (owner 2026-12-14): the opening tables take an on-account entry and a bill without a number. The
// Down refuses while either is held (it would break the restored CHECKs and index: a rollback never
// destroys business records), runs once neither is, and the Up applies again.
func TestMigration_OpeningOnAccountDownRefusesWhatItWouldBreak(t *testing.T) {
	dsn := startPostgres(t)
	db, err := goose.OpenDBWithDriver("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	if err := goose.UpToContext(ctx, db, dir, openingOnAccount); err != nil {
		t.Fatalf("up: %v", err)
	}

	tenantID, at := uuid.NewString(), time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// replica: the rows' parents (customer, supplier, membership) are not the point; the foreign keys are skipped
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SET LOCAL session_replication_role = replica`, nil},
		{`INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days,
			open_paise, import_id, created_at, created_by_membership_id)
			VALUES ($1, $2, $3, 'on_account', '', '2026-11-01', '2026-11-01', 0, -10000, $4, $5, $6)`,
			[]any{uuid.NewString(), tenantID, uuid.NewString(), uuid.NewString(), at, uuid.NewString()}},
		{`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days,
			open_paise, outstanding_paise, import_id, created_at, updated_at, created_by_membership_id)
			VALUES ($1, $2, $3, 'bill', '', '2026-11-01', '2026-12-01', 30, 10000, 10000, $4, $5, $5, $6)`,
			[]any{uuid.NewString(), tenantID, uuid.NewString(), uuid.NewString(), at, uuid.NewString()}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("exec %.60s: %v (rollback: %v)", q.sql, err, tx.Rollback())
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	for _, table := range []string{"orders.opening_receivables", "purchase.opening_payables"} {
		err := goose.DownToContext(ctx, db, dir, beforeOpeningOnAccount)
		if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") { // the guard's RAISE, not a broken CHECK
			t.Fatalf("down while %s holds a row it would break: %v, want the Down refused", table, err)
		}
		exec(ctx, t, db, `DELETE FROM `+table)
	}
	if err := goose.DownToContext(ctx, db, dir, beforeOpeningOnAccount); err != nil {
		t.Fatalf("down once neither is held: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, openingOnAccount); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
