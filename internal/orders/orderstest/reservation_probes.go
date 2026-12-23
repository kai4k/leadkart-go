package orderstest

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// ReservationRequestID is the id of the order's current stock reservation request.
func ReservationRequestID(ctx context.Context, tx pgx.Tx, orderID string) (string, error) {
	id, err := pgconv.ParseUUID("order id", orderID)
	if err != nil {
		return "", err
	}
	o, err := db.New(tx).GetOrderByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read order %s: %w", orderID, err)
	}
	return uuid.UUID(o.ReservationRequestID.Bytes).String(), nil
}
