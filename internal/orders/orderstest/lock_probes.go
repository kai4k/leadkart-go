package orderstest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// LockOrder takes the order's row lock (the shipped GetOrderByIDForUpdate) and holds it until the caller's
// transaction ends, as an order writer does.
func LockOrder(ctx context.Context, tx pgx.Tx, orderID string) error {
	id, err := pgconv.ParseUUID("order id", orderID)
	if err != nil {
		return err
	}
	if _, err := db.New(tx).GetOrderByIDForUpdate(ctx, id); err != nil {
		return fmt.Errorf("lock order %s: %w", orderID, err)
	}
	return nil
}
