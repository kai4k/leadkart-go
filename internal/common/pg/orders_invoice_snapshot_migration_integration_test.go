//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: a raw insert is the only way to put a row under the Down guard.
package pg_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const invoiceSnapshotMigration = 20261231600001

// Rolling the snapshot blocks back would lose what issued invoices printed, so the Down refuses while any exists.
func TestOrdersInvoiceSnapshotMigration_DownKeepsSnapshots(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	applyMigrations(t, dsn)
	ctx, dir := t.Context(), migrationsDir(t)

	replicaExec(ctx, t, db, insertIssuedInvoice, uuid.NewString(), uuid.NewString(), uuid.NewString(), int64(1), uuid.NewString(), nil)
	requireDownRefused(ctx, t, db, dir, invoiceSnapshotMigration-1, "snapshots that would be lost")
	exec(ctx, t, db, `DELETE FROM orders.invoices`)
	if err := goose.DownToContext(ctx, db, dir, invoiceSnapshotMigration-1); err != nil {
		t.Fatalf("down with no invoice: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, invoiceSnapshotMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
