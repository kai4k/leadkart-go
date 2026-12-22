//go:build integration

// arch-test:no-timeout-needed — every call uses a context bounded in openingMigrationDB against a per-test container whose
// startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: the constraints under test are only reachable by writing the
// rows the aggregate would never write.
package pg_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	ordersOrderStockState  = 20261229030002
	ordersBatchAllocations = 20261229030003
)

func requireCheckViolation(t *testing.T, name string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Errorf("%s: %v, want a check violation (23514)", name, err)
	}
}

// An order that asked for stock says when.
func TestOrdersStockStateMigration_RequestedAtFollowsState(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersOrderStockState)
	orderID, tenantID, actor := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	replicaExec(ctx, t, db, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
		subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
		company_state_code, place_of_supply, round_off_rule)
		VALUES ($1, $2, $3, $4, 'confirmed', '[]'::jsonb, 1000, 0, 1000, $5, $6, 1, $6, '29', '29', false)`,
		orderID, tenantID, uuid.NewString(), uuid.NewString(), at, actor)

	for name, set := range map[string]string{
		"held without a time":   `stock_state = 'held'`,
		"held without a member": `stock_state = 'held', stock_requested_at = now()`,
		"a time without stock":  `stock_requested_at = now()`,
		"an unknown state":      `stock_state = 'lost', stock_requested_at = now(), stock_requested_by_membership_id = gen_random_uuid()`,
		"shortfalls not a list": `stock_shortfalls = '{}'::jsonb`,
	} {
		_, err := db.ExecContext(ctx, `UPDATE orders.orders SET `+set+` WHERE id = $1`, orderID)
		requireCheckViolation(t, name, err)
	}
}

func TestOrdersBatchAllocationsMigration_Checks(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersBatchAllocations)
	insert := func(month string, quantity int) error {
		_, err := db.ExecContext(ctx, `INSERT INTO orders.order_batch_allocations (tenant_id, reservation_request_id, order_id,
			product_id, batch_id, quantity, batch_number, expiry_month, mrp_paise, reserved_at, created_by_membership_id)
			VALUES ($1, $2, $3, $4, $5, $6, 'B1', $7, 100, now(), $4)`,
			uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), quantity, month)
		return err
	}
	requireCheckViolation(t, "month 13", insert("2026-13", 1))
	requireCheckViolation(t, "no quantity", insert("2026-12", 0))
}
