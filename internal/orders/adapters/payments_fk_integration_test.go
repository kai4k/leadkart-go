//go:build integration

// arch-test:no-timeout-needed — one short tenant-scoped transaction on the per-test clone database.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TestPaymentsForeignKey_RefusesARowForAnUnknownOrder pins the foreign key from orders.payments to orders.orders: the
// database itself refuses a payment whose order does not exist for the tenant, whatever the repository checks.
func TestPaymentsForeignKey_RefusesARowForAnUnknownOrder(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tid := uuid.NewString()
	err := pg.NewTransactor(pool).WithinTxPgxTenant(t.Context(), tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		e := ownerseed.New(tx).OrdersIZInsertPaymentOfOrder(ctx, ownerseed.OrdersIZInsertPaymentOfOrderParams{
			ID: uuid.NewString(), TenantID: tid, OrderID: uuid.NewString(), MembershipID: uuid.NewString(), CustomerLeadID: uuid.NewString()})
		return e
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "23503", pgErr.Code)
	require.Equal(t, "fk_orders_payments_order", pgErr.ConstraintName)
}
