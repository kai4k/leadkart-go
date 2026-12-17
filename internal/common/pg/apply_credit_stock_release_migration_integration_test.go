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
	orderStockReleaseMigration      = 20261217010008
	stockRequestOrderKindsMigration = 20261217010009
	notesWithdrawnMigration         = 20261217010010
	orderRecordsKeptMigration       = 20261217010011
)

// Apply credit plan 2 T8: an existing note serves the pack it was created for (packed_at filled from its own created_at,
// pre-launch), withdrawn_at is set exactly while a note is withdrawn, and the Downs refuse while a withdrawn note, a
// recorded reopen, an order reservation or release in the ledger, an order waiting for its stock release, or a recorded
// order cancel exists (roll forward instead); emptied, they run and the set applies again (fix round: 010008's and
// 010011's guards).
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

	// a pack recorded on a dispatching note (T8 re-review 2): all its columns or none, and it stops 010010's Down
	if _, err := db.ExecContext(ctx, `UPDATE dispatch.consignment_notes SET pending_repack_packed_at = $2 WHERE id = $1`, noteID, at); err == nil {
		t.Fatal("a pending repack without its details was accepted")
	}
	exec(ctx, t, db, `UPDATE dispatch.consignment_notes SET pending_repack_packed_at = $2, pending_repack_carrier_name = 'Delhivery',
		pending_repack_box_count = 2, pending_repack_weight_grams = 900, pending_repack_by_membership_id = $3 WHERE id = $1`, noteID, at.Add(2*time.Hour), actor)
	requireDownRefused(ctx, t, db, dir, notesWithdrawnMigration-1, "a pack waits on a note")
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

	// an order waiting for its stock release stops 010008's Down
	replicaExec(ctx, t, db, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
		subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
		company_state_code, place_of_supply, round_off_rule, stock_release_request_id, stock_release_requested_at)
		VALUES ($1, $2, $3, $4, 'quotation_approved', '[]'::jsonb, 1000, 0, 1000, $5, $6, 1, $6, '29', '29', false, $7, $5)`,
		orderID, tenantID, uuid.NewString(), uuid.NewString(), at, actor, uuid.NewString())
	requireDownRefused(ctx, t, db, dir, orderStockReleaseMigration-1, "an order waits for its stock release")
	exec(ctx, t, db, `UPDATE orders.orders SET stock_release_request_id = NULL, stock_release_requested_at = NULL WHERE id = $1`, orderID)
	if err := goose.DownToContext(ctx, db, dir, orderStockReleaseMigration-1); err != nil {
		t.Fatalf("down once no order waits for its stock release: %v", err)
	}
	exec(ctx, t, db, `DELETE FROM orders.orders WHERE id = $1`, orderID)

	// a recorded order cancel stops 010011's Down
	if err := goose.UpToContext(ctx, db, dir, orderRecordsKeptMigration); err != nil {
		t.Fatalf("up to the kept order records: %v", err)
	}
	exec(ctx, t, db, `INSERT INTO dispatch.order_cancellations (tenant_id, order_id, reason, cancelled_at, created_by_membership_id) VALUES ($1, $2, 'customer left', $3, $4)`,
		tenantID, orderID, at, actor)
	requireDownRefused(ctx, t, db, dir, orderRecordsKeptMigration-1, "an order cancel is recorded")
	exec(ctx, t, db, `DELETE FROM dispatch.order_cancellations WHERE tenant_id = $1`, tenantID)
	if err := goose.DownToContext(ctx, db, dir, orderRecordsKeptMigration-1); err != nil {
		t.Fatalf("down once no cancel is recorded: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, orderRecordsKeptMigration); err != nil {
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

// replicaExec runs one statement with foreign keys off (session_replication_role = replica): the row's parents are not
// the point of a migration guard test.
func replicaExec(ctx context.Context, t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatalf("replica: %v (rollback: %v)", err, tx.Rollback())
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("exec: %v (rollback: %v)", err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

const (
	orderCancelMoneyMigration   = 20261217010012
	receiptEffectsKeptMigration = 20261217010013
)

// Apply credit plan 2 T9: only a cancelled order names its cancel's money choice, from the set; the Down refuses while a
// receipt cancel's order step is recorded or an order's cancel names its money choice (roll forward instead), and runs
// once neither is left.
func TestMigration_OrdersOrderCancelMoney_ConstraintsAndDownGuard(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, receiptEffectsKeptMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	tenantID, orderID, actor := uuid.NewString(), uuid.NewString(), uuid.NewString()
	replicaExec(ctx, t, db, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
		subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
		company_state_code, place_of_supply, round_off_rule)
		VALUES ($1, $2, $3, $4, 'confirmed', '[]'::jsonb, 1000, 0, 1000, $5, $6, 1, $6, '29', '29', false)`,
		orderID, tenantID, uuid.NewString(), uuid.NewString(), at, actor)
	if _, err := db.ExecContext(ctx, `UPDATE orders.orders SET cancel_money = 'refund' WHERE id = $1`, orderID); err == nil ||
		!strings.Contains(err.Error(), "orders_orders_cancel_money_cancelled_check") {
		t.Fatalf("a money choice on an order not cancelled: %v, want orders_orders_cancel_money_cancelled_check", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE orders.orders SET state = 'cancelled', cancel_money = 'split' WHERE id = $1`, orderID); err == nil {
		t.Fatal("a money choice outside the set was accepted")
	}
	exec(ctx, t, db, `UPDATE orders.orders SET state = 'cancelled', cancel_money = 'keep_as_advance' WHERE id = $1`, orderID)
	requireDownRefused(ctx, t, db, dir, orderCancelMoneyMigration-1, "names its money choice")

	exec(ctx, t, db, `UPDATE orders.orders SET cancel_money = NULL WHERE id = $1`, orderID)
	replicaExec(ctx, t, db, `INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at,
		created_by_membership_id) VALUES ($1, $2, $3, 'applied', '', 'cancelled', $4, $5)`, tenantID, uuid.NewString(), orderID, at, actor)
	requireDownRefused(ctx, t, db, dir, orderCancelMoneyMigration-1, "order steps are recorded")

	exec(ctx, t, db, `DELETE FROM orders.receipt_order_effects WHERE tenant_id = $1`, tenantID)
	if err := goose.DownToContext(ctx, db, dir, orderCancelMoneyMigration-1); err != nil {
		t.Fatalf("down once nothing is recorded: %v", err)
	}
	exec(ctx, t, db, `DELETE FROM orders.orders WHERE id = $1`, orderID)
	if err := goose.UpToContext(ctx, db, dir, receiptEffectsKeptMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
