//go:build integration

// arch-test:no-timeout-needed — every call uses a context bounded in openingMigrationDB against a per-test container whose
// startup is bounded in startPostgres.
// arch-test:raw-sql-justified — goose schema-migration test: writes an order and its payment straight into the tables to
// prove the fill, the NOT NULL and the index across the migration, which no typed helper can do.
package pg_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const (
	ordersPaymentsCustomer       = 20261215010015
	beforeOrdersPaymentsCustomer = 20261215010014
)

// Plan 2 Task 11 fix round (review M6): a payment names its order's customer (migration 20261215010015), so a rep's Home
// walks each customer's newest payments through idx_orders_payments_customer_received. A payment recorded before the
// migration takes its order's customer; the column is then NOT NULL; the Down drops the column and the index, and the
// Up fills it again.
func TestOrdersPaymentsCustomerMigration_CopiesTheOrdersCustomer(t *testing.T) {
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

	customerOf := func() (customer string, notNull, index bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT p.customer_lead_id::text,
			(SELECT a.attnotnull FROM pg_attribute a WHERE a.attrelid = 'orders.payments'::regclass AND a.attname = 'customer_lead_id'),
			to_regclass('orders.idx_orders_payments_customer_received') IS NOT NULL
			FROM orders.payments p WHERE p.id = $1`, payment).Scan(&customer, &notNull, &index); err != nil {
			t.Fatalf("read the payment's customer: %v", err)
		}
		return customer, notNull, index
	}
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"up", func() error { return goose.UpToContext(ctx, db, dir, ordersPaymentsCustomer) }},
		{"down, then up again", func() error {
			if err := goose.DownToContext(ctx, db, dir, beforeOrdersPaymentsCustomer); err != nil {
				return err
			}
			var column bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'orders.payments'::regclass
				AND attname = 'customer_lead_id' AND NOT attisdropped)`).Scan(&column); err != nil || column {
				t.Fatalf("after the Down: customer_lead_id present = %v (%v); want it gone", column, err)
			}
			return goose.UpToContext(ctx, db, dir, ordersPaymentsCustomer)
		}},
	} {
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if customer, notNull, index := customerOf(); customer != lead || !notNull || !index {
			t.Fatalf("after %s: customer %s (want the order's %s), NOT NULL %v, index %v", step.name, customer, lead, notNull, index)
		}
	}
	err := ownerErr(ctx, t, db, `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at,
		recorded_by_membership_id) VALUES (gen_random_uuid(), $1, $2, 'full', 'neft', 100, now(), now(), gen_random_uuid())`, tenantID, orderID)
	requireRefused(t, "a payment that names no customer", err, "23502", "customer_lead_id")
}
