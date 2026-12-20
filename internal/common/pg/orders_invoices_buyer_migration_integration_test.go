//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-justified — goose schema-migration test: a raw insert is the only way to put an invoice row under
// the Down guard under test.
package pg_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const invoiceBuyerSnapshotMigration = 20261231400005

// Dropping the buyer snapshot would destroy who each invoice billed (ADR 0071): the Down runs while no invoice exists and
// refuses once one does.
func TestOrdersInvoicesMigration_BuyerSnapshotDownGuard(t *testing.T) {
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	dir := migrationsDir(t)
	if err := goose.UpToContext(ctx, db, dir, invoiceBuyerSnapshotMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := goose.DownToContext(ctx, db, dir, invoiceBuyerSnapshotMigration-1); err != nil {
		t.Fatalf("down with no invoice: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, invoiceBuyerSnapshotMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	replicaExec(ctx, t, db, insertIssuedInvoice, uuid.NewString(), uuid.NewString(), uuid.NewString(), int64(1), uuid.NewString(), nil)
	requireDownRefused(ctx, t, db, dir, invoiceBuyerSnapshotMigration-1, "invoices exist")
}
