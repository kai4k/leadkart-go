//go:build integration

// arch-test:raw-sql-justified — goose migration test: writes notes, reopens and ledger rows straight into the tables to
// prove the fill, the constraints and the Down guards, which no typed helper can do across migrations.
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
	stockRequestOrderKindsMigration = 20261215010009
	notesWithdrawnMigration         = 20261215010010
)

// Apply credit plan 2 T8: an existing note serves the pack it was created for (packed_at filled from its own created_at,
// pre-launch), withdrawn_at is set exactly while a note is withdrawn, and the Downs refuse while a withdrawn note, a
// recorded reopen, or an order reservation or release is in the ledger (roll forward instead); emptied, they run and
// the set applies again.
func TestMigration_ApplyCreditStockRelease_FillConstraintsAndDownGuards(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, notesWithdrawnMigration-1); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	tenantID, noteID, orderID, actor := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(ctx, t, db, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, $4, 'pending', 'Blue Dart', 1, 500, $5, $6)`, noteID, tenantID, orderID, uuid.NewString(), at, actor)

	if err := goose.UpToContext(ctx, db, dir, notesWithdrawnMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	var packedAt time.Time
	if err := db.QueryRowContext(ctx, `SELECT packed_at FROM dispatch.consignment_notes WHERE id = $1`, noteID).Scan(&packedAt); err != nil {
		t.Fatal(err)
	}
	if !packedAt.Equal(at) {
		t.Fatalf("packed_at %s, want the note's own created_at %s", packedAt, at)
	}
	if _, err := db.ExecContext(ctx, `UPDATE dispatch.consignment_notes SET status = 'withdrawn' WHERE id = $1`, noteID); err == nil {
		t.Fatal("a withdrawn note without withdrawn_at was accepted")
	}
	exec(ctx, t, db, `UPDATE dispatch.consignment_notes SET status = 'withdrawn', withdrawn_at = $2 WHERE id = $1`, noteID, at.Add(time.Hour))
	requireDownRefused(ctx, t, db, dir, notesWithdrawnMigration-1, "a note is withdrawn or a reopen is recorded")

	exec(ctx, t, db, `UPDATE dispatch.consignment_notes SET status = 'pending', withdrawn_at = NULL WHERE id = $1`, noteID)
	exec(ctx, t, db, `INSERT INTO dispatch.order_reopens (tenant_id, order_id, reopened_at, created_by_membership_id) VALUES ($1, $2, $3, $4)`,
		tenantID, orderID, at.Add(time.Hour), actor)
	requireDownRefused(ctx, t, db, dir, notesWithdrawnMigration-1, "a note is withdrawn or a reopen is recorded")
	exec(ctx, t, db, `DELETE FROM dispatch.order_reopens WHERE tenant_id = $1`, tenantID)
	exec(ctx, t, db, `DELETE FROM dispatch.consignment_notes WHERE tenant_id = $1`, tenantID)

	// the ledger's order kinds: a release in the ledger stops 010009's Down
	if err := goose.DownToContext(ctx, db, dir, stockRequestOrderKindsMigration); err != nil {
		t.Fatalf("down to the ledger kinds: %v", err)
	}
	// replica: the ledger row's company is not the point; its foreign key is skipped
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatalf("replica: %v (rollback: %v)", err, tx.Rollback())
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inventory.stock_requests (id, tenant_id, kind, source_id, outcome, reason, answer, created_by_membership_id, decided_at)
		VALUES ($1, $2, 'order_release', $3, 'done', '', '{}', $4, $5)`, uuid.NewString(), tenantID, orderID, actor, at); err != nil {
		t.Fatalf("ledger row: %v (rollback: %v)", err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	requireDownRefused(ctx, t, db, dir, stockRequestOrderKindsMigration-1, "order reservations or releases are decided")
	exec(ctx, t, db, `DELETE FROM inventory.stock_requests WHERE tenant_id = $1`, tenantID)
	if err := goose.DownToContext(ctx, db, dir, stockRequestOrderKindsMigration-1); err != nil {
		t.Fatalf("down once the ledger holds no order kind: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, notesWithdrawnMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// requireDownRefused is a Down to version that refuses with want in its message.
func requireDownRefused(ctx context.Context, t *testing.T, db *sql.DB, dir string, version int64, want string) {
	t.Helper()
	if err := goose.DownToContext(ctx, db, dir, version); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("down to %d: %v; want a refusal naming %q", version, err, want)
	}
}
