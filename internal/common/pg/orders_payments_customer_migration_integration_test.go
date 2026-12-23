//go:build integration

// arch-test:no-timeout-needed — every call uses a context bounded in openingMigrationDB against a per-test container whose
// startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: writes an order and its payment straight into the tables to
// prove the guard, the NOT NULL and the index across the migration, which no typed helper can do.
package pg_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const (
	ordersPaymentsCustomer       = 20261217010015
	beforeOrdersPaymentsCustomer = 20261217010014
)

// Plan 2 Task 11 fix round (review M6, N1): a payment names its order's customer (migration 20261217010015), so a rep's
// Home walks each customer's newest payments through idx_orders_payments_customer_received. Pre-launch nothing is
// backfilled: the Up refuses while any payment exists and changes nothing; on an empty table it adds the column NOT NULL
// and the index; the Down drops both and the Up adds them again.
func TestOrdersPaymentsCustomerMigration_RefusesWhilePaymentsExistAndAddsTheColumnToAnEmptyTable(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, beforeOrdersPaymentsCustomer)
	tenantID, orderID, lead, actor, at := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), time.Now().UTC()
	replicaExec(ctx, t, db, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
		subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
		company_state_code, place_of_supply, round_off_rule)
		VALUES ($1, $2, $3, $4, 'confirmed', '[]'::jsonb, 1000, 0, 1000, $5, $6, 1, $6, '29', '29', false)`,
		orderID, tenantID, uuid.NewString(), lead, at, actor)
	payment := uuid.NewString()
	replicaExec(ctx, t, db, `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at,
		recorded_by_membership_id) VALUES ($1, $2, $3, 'full', 'neft', 1000, $4, $4, $5)`, payment, tenantID, orderID, at, actor)

	shape := func() (column, notNull, index bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'orders.payments'::regclass AND attname = 'customer_lead_id' AND NOT attisdropped),
			COALESCE((SELECT a.attnotnull FROM pg_attribute a WHERE a.attrelid = 'orders.payments'::regclass
				AND a.attname = 'customer_lead_id' AND NOT a.attisdropped), false),
			to_regclass('orders.idx_orders_payments_customer_received') IS NOT NULL`).Scan(&column, &notNull, &index); err != nil {
			t.Fatalf("read the payments shape: %v", err)
		}
		return column, notNull, index
	}

	// 1. A payment exists: the Up refuses, naming the fix, and changes nothing.
	err := goose.UpToContext(ctx, db, dir, ordersPaymentsCustomer)
	if err == nil || !strings.Contains(err.Error(), "never backfilled") {
		t.Fatalf("the Up with a payment present: %v, want the refusal naming the pre-launch recreate", err)
	}
	if column, _, index := shape(); column || index {
		t.Fatalf("after the refusal: column %v, index %v; want neither (nothing changed)", column, index)
	}

	// 2. The table is empty (the database was recreated): the Up adds the column NOT NULL and the index.
	replicaExec(ctx, t, db, `DELETE FROM orders.payments WHERE id = $1`, payment)
	if err := goose.UpToContext(ctx, db, dir, ordersPaymentsCustomer); err != nil {
		t.Fatalf("the Up on an empty table: %v", err)
	}
	if column, notNull, index := shape(); !column || !notNull || !index {
		t.Fatalf("after the Up: column %v, NOT NULL %v, index %v; want all three", column, notNull, index)
	}
	requireRefused(t, "a payment that names no customer", ownerErr(ctx, t, db, `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method,
		amount_paise, received_at, recorded_at, recorded_by_membership_id) VALUES (gen_random_uuid(), $1, $2, 'full', 'neft', 100, now(), now(),
		gen_random_uuid())`, tenantID, orderID), "23502", "customer_lead_id")

	// 3. Down, then Up again.
	if err := goose.DownToContext(ctx, db, dir, beforeOrdersPaymentsCustomer); err != nil {
		t.Fatalf("the Down: %v", err)
	}
	if column, _, index := shape(); column || index {
		t.Fatalf("after the Down: column %v, index %v; want neither", column, index)
	}
	if err := goose.UpToContext(ctx, db, dir, ordersPaymentsCustomer); err != nil {
		t.Fatalf("the Up again: %v", err)
	}
	if column, notNull, index := shape(); !column || !notNull || !index {
		t.Fatalf("after Down then Up: column %v, NOT NULL %v, index %v; want all three", column, notNull, index)
	}
}
