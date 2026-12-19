//go:build integration

// arch-test:no-timeout-needed — every test bounds its context with bounded(t, …), which is context.WithTimeout.

// arch-test:raw-sql-justified — reads the rows the writer keeps (no query serves them yet), seeds the planner's
// statistics and proves the application role may not delete them.
package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

const allocationLead = "44444444-4444-4444-8444-444444444444"

func allocationRow(month string) command.BatchAllocation {
	return command.BatchAllocation{ProductID: uuid.NewString(), BatchID: uuid.NewString(), BatchNumber: "B1",
		ExpiryMonth: month, MRPPaise: 100, Quantity: 2}
}

// allocationRows reads the order's rows as "request:current|superseded".
func (b moneyBooks) allocationRows(orderID string) []string {
	b.t.Helper()
	var out []string
	require.NoError(b.t, b.tx.WithinTxPgxTenant(b.ctx, b.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT reservation_request_id::text || ':' || CASE WHEN superseded_at IS NULL THEN 'current' ELSE 'superseded' END
			FROM orders.order_batch_allocations WHERE order_id = $1 ORDER BY 1`, orderID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}))
	return out
}

func TestBatchAllocations_ReReservationSupersedesAndKeeps(t *testing.T) {
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	o := b.newOrder(allocationLead).ID().String()
	writer := adapters.NewBatchAllocations(b.pool, b.tx)
	first, second := "55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666"
	rows := []command.BatchAllocation{allocationRow("2027-05")}

	require.NoError(t, writer.ReplaceCurrent(b.ctx, b.tid, o, first, rows, b.actor, nowUTC()))
	require.NoError(t, writer.ReplaceCurrent(b.ctx, b.tid, o, first, rows, b.actor, nowUTC()), "the same answer twice adds nothing")
	require.Equal(t, []string{first + ":current"}, b.allocationRows(o))

	require.NoError(t, writer.ReplaceCurrent(b.ctx, b.tid, o, second, []command.BatchAllocation{allocationRow("2027-06")}, b.actor, nowUTC()))
	require.Equal(t, []string{first + ":superseded", second + ":current"}, b.allocationRows(o))

	err := b.tx.WithinTxPgxTenant(b.ctx, b.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM orders.order_batch_allocations WHERE order_id = $1`, o)
		return err
	})
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "%v", err)
	require.Equal(t, "42501", pgErr.Code)
}

// The order's stock state and its batches are one write: a batch the table refuses leaves the order awaiting.
func TestStockAnswers_RefusedBatchLeavesTheOrderAwaiting(t *testing.T) {
	// arch-test:serial — integration: its own company's books on the shared database
	b := newMoneyBooks(t)
	b.ctx = bounded(t, b.ctx)
	o := b.newOrder(allocationLead, func(o *order.Order) error {
		return o.Confirm(order.ConfirmInput{Actor: b.actor, Now: nowUTC(), ReservationRequestID: "77777777-7777-4777-8777-777777777777"})
	})
	require.Equal(t, order.StockAwaiting, b.reload(o).StockState())
	h := command.NewStockReservedHandler(b.tx, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewBatchAllocations(b.pool, b.tx), nowUTC)
	cmd := command.StockReservedCommand{TenantID: b.tid, OrderID: o.ID(), RequestID: o.ReservationRequestID(),
		Allocations: []command.BatchAllocation{allocationRow("2027-13")}}

	require.Error(t, h.Handle(b.ctx, cmd))
	require.Equal(t, order.StockAwaiting, b.reload(o).StockState())

	cmd.Allocations = []command.BatchAllocation{allocationRow("2027-12")}
	require.NoError(t, h.Handle(b.ctx, cmd))
	require.Equal(t, order.StockHeld, b.reload(o).StockState())
	require.Len(t, b.allocationRows(o.ID().String()), 1)
}

// Superseding an order's current rows walks the partial index under a custom and a generic plan, never the company's.
func TestBatchAllocations_CurrentReadUsesThePartialIndex(t *testing.T) {
	ctx := bounded(t, t.Context())
	const seed = "oba"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	const table = "orders.order_batch_allocations"
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
		tail.Rows(table))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.order_batch_allocations (tenant_id, reservation_request_id, order_id, product_id, batch_id,
			quantity, batch_number, expiry_month, mrp_paise, reserved_at, created_by_membership_id)
		SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'r' || (g / 15))::uuid, md5($1::text || 'o' || (g / 15))::uuid, md5($1::text || 'p' || g)::uuid,
		       md5($1::text || 'b' || g)::uuid, 1, 'B', '2027-05', 100, now(), md5($1::text || 'm')::uuid
		FROM generate_series(0, 29999) g`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE `+table)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, table)

	tid := pgtest.Company(seed, 0)
	st := pgtest.ShippedStatement(t, "sql/batch_allocations.sql", "SupersedeOrderBatchAllocations")
	args := st.Args(t, nil, map[string]any{
		"superseded_at": nowUTC(), "tenant_id": tid, "order_id": uuid.NewString(), "reservation_request_id": uuid.NewString(),
	})
	for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, args...) {
		reads := 0
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			if n.Relation != "order_batch_allocations" || n.NodeType == "ModifyTable" {
				return
			}
			reads++
			require.Equal(t, "Index Scan", n.NodeType, "%s:\n%s", mode, plan)
			require.Equal(t, "idx_orders_batch_allocations_current", n.IndexName, "%s:\n%s", mode, plan)
			require.Regexp(t, `\btenant_id = .*\border_id = [^A]`, n.IndexCond, "%s:\n%s", mode, plan)
		})
		require.Positive(t, reads, "%s:\n%s", mode, plan)
	}
}
