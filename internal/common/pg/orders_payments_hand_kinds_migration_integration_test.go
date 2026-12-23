//go:build integration

// arch-test:no-timeout-needed — every call uses a context bounded in openingMigrationDB against a per-test container whose
// startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: writes payments straight into the table to prove the guard and
// the CHECK across the migration, which no typed helper can do (the domain refuses the very rows under test).
package pg_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const (
	ordersPaymentsHandKinds       = 20261217010016
	beforeOrdersPaymentsHandKinds = 20261217010015
)

// insertKindPayment writes one payment of kind and method, with cheque_id ($3, NULL for none), as the owner.
const insertKindPayment = `INSERT INTO orders.payments (id, tenant_id, order_id, customer_lead_id, kind, method, amount_paise, received_at,
	recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation)
	VALUES (gen_random_uuid(), $4, gen_random_uuid(), gen_random_uuid(), $1, $2, 100, now(), now(), gen_random_uuid(), $3::uuid,
	        CASE WHEN $3::uuid IS NULL THEN NULL ELSE 1 END)`

// Apply credit plan 2 Task 13: money received by hand is a receipt, so orders.payments keeps only a cheque's lines (full
// and cheque_return, each with its cheque_id), the refunds and the cancel settlement's transfer_out (never on a cheque,
// T1's orders_payments_transfer_check). The hand full payment and the token kind are refused by
// orders_payments_kinds_check.
func TestOrdersPaymentsMigration_ChequeKindsOnly(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersPaymentsHandKinds)
	tenant, cheque := uuid.NewString(), uuid.NewString()
	for _, c := range []struct {
		name         string
		kind, method string
		cheque       any
	}{
		{"a cleared cheque line", "full", "cheque", cheque},
		{"a cheque line the bank returned", "cheque_return", "cheque", cheque},
		{"a refund without a cheque", "refund", "neft", nil},
		{"a refund paid by cheque", "refund", "cheque", nil},
		{"a transfer out without a cheque", "transfer_out", "order_transfer", nil},
	} {
		if err := ownerErr(ctx, t, db, insertKindPayment, c.kind, c.method, c.cheque, tenant); err != nil {
			t.Errorf("%s: %v, want accepted", c.name, err)
		}
	}
	for _, c := range []struct {
		name, constraint string
		kind, method     string
		cheque           any
	}{
		{"a full payment by hand", "orders_payments_kinds_check", "full", "upi", nil},
		{"a cheque return without its cheque", "orders_payments_kinds_check", "cheque_return", "cheque", nil},
		{"a token", "orders_payments_kinds_check", "token", "upi", nil},
		{"a token on a cheque", "orders_payments_kinds_check", "token", "cheque", uuid.NewString()},
		{"a transfer out on a cheque", "orders_payments_transfer_check", "transfer_out", "order_transfer", uuid.NewString()},
	} {
		requireRefused(t, c.name, ownerErr(ctx, t, db, insertKindPayment, c.kind, c.method, c.cheque, tenant), "23514", c.constraint)
	}
}

// Pre-launch nothing is converted: the Up refuses while a token payment or a hand full payment exists, and changes
// nothing; a cleared cheque line does not stop it. The Down widens the kinds again and the Up runs once more.
func TestOrdersPaymentsMigration_HandKindsUpRefusesTheRetiredRows(t *testing.T) {
	t.Parallel()
	ctx, db, dir := openingMigrationDB(t, beforeOrdersPaymentsHandKinds)
	tenant := uuid.NewString()
	constraintExists := func() bool {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_constraint WHERE conname = 'orders_payments_kinds_check'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	for _, c := range []struct {
		name, kind, method string
	}{{"a token payment", "token", "upi"}, {"a hand full payment", "full", "neft"}} {
		ownerRow(ctx, t, db, insertKindPayment, c.kind, c.method, nil, tenant)
		err := goose.UpToContext(ctx, db, dir, ordersPaymentsHandKinds)
		if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") {
			t.Fatalf("up while %s exists: %v, want the guard's refusal", c.name, err)
		}
		if constraintExists() {
			t.Fatalf("the refused Up (%s) left orders_payments_kinds_check behind", c.name)
		}
		exec(ctx, t, db, `DELETE FROM orders.payments`)
	}
	ownerRow(ctx, t, db, insertKindPayment, "full", "cheque", uuid.NewString(), tenant)
	if err := goose.UpToContext(ctx, db, dir, ordersPaymentsHandKinds); err != nil {
		t.Fatalf("up with only a cleared cheque line: %v", err)
	}
	if !constraintExists() {
		t.Fatal("after the Up: orders_payments_kinds_check is missing")
	}
	if err := goose.DownToContext(ctx, db, dir, beforeOrdersPaymentsHandKinds); err != nil {
		t.Fatalf("the Down: %v", err)
	}
	if constraintExists() {
		t.Fatal("after the Down: orders_payments_kinds_check is still there")
	}
	if err := ownerErr(ctx, t, db, insertKindPayment, "token", "upi", nil, tenant); err != nil {
		t.Fatalf("after the Down a token is a kind again: %v", err)
	}
	exec(ctx, t, db, `DELETE FROM orders.payments WHERE kind = 'token'`)
	if err := goose.UpToContext(ctx, db, dir, ordersPaymentsHandKinds); err != nil {
		t.Fatalf("the Up again: %v", err)
	}
}
