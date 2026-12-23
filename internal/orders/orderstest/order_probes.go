// Package orderstest holds Orders probes for tests in other packages.
//
// Every function goes through a shipped [db.Queries] method inside the tenant-scoped
// transaction the caller holds, so a test never writes SQL.
package orderstest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// OrderState is the order's state and whether it has a dispatch time.
func OrderState(ctx context.Context, tx pgx.Tx, orderID string) (state string, dispatched bool, err error) {
	id, err := pgconv.ParseUUID("order id", orderID)
	if err != nil {
		return "", false, err
	}
	o, err := db.New(tx).GetOrderByID(ctx, id)
	if err != nil {
		return "", false, fmt.Errorf("read order %s: %w", orderID, err)
	}
	return o.State, o.DispatchedAt.Valid, nil
}
