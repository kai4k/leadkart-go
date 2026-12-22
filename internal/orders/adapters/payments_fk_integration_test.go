//go:build integration

// arch-test:no-timeout-needed — one short tenant-scoped transaction on the per-test clone database.
// arch-test:raw-sql-reason — pins the database's own foreign-key refusal: the repository's insert reads the order
// and so never reaches the constraint, only a raw insert does.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// TestPaymentsForeignKey_RefusesARowForAnUnknownOrder pins the foreign key from orders.payments to orders.orders: the
// database itself refuses a payment whose order does not exist for the tenant, whatever the repository checks.
func TestPaymentsForeignKey_RefusesARowForAnUnknownOrder(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tid := uuid.NewString()
	err := pg.NewTransactor(pool).WithinTxPgxTenant(t.Context(), tid, func(ctx context.Context, tx pgx.Tx) error {
		_, e := tx.Exec(ctx, `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at,
			recorded_by_membership_id, customer_lead_id) VALUES ($1, $2, $3, 'refund', 'upi', 25000, now(), now(), $4, $5)`,
			uuid.NewString(), tid, uuid.NewString(), uuid.NewString(), uuid.NewString())
		return e
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "23503", pgErr.Code)
	require.Equal(t, "fk_orders_payments_order", pgErr.ConstraintName)
}
