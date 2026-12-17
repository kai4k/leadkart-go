package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// An order sent back to quotation releases its stock by saga (apply credit plan 2 T8, ADR 0086): the order moves in its
// own transaction ([ApplyReceiptCancelHandler], the choice back_to_quotation) and publishes orders.order_reopened.v1;
// Inventory releases the hold in its own schema and answers inventory.order_stock_released.v1, and Dispatch withdraws a packed order's note in its own. The order waits for
// Inventory's answer before a confirm may run again. Each step holds the order row only (O); no money is written here.

// StockReleasedCommand is Inventory's answer to the release ReleaseRequestID of the order.
type StockReleasedCommand struct {
	TenantID         tenant.ID
	OrderID          order.ID
	ReleaseRequestID string
}

// StockReleasedHandler ends the order's wait for its stock release when the answer is for the release it waits for;
// a stale answer (an earlier reopen's) or a redelivery changes nothing.
type StockReleasedHandler struct {
	orders order.Repository
}

// NewStockReleasedHandler wires the handler.
func NewStockReleasedHandler(orders order.Repository) StockReleasedHandler {
	if orders == nil {
		panic("command: NewStockReleasedHandler requires the orders")
	}
	return StockReleasedHandler{orders: orders}
}

// Handle takes the answer under the order's lock.
func (h StockReleasedHandler) Handle(ctx context.Context, cmd StockReleasedCommand) error {
	if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		return o.StockReleased(cmd.ReleaseRequestID), nil
	}); err != nil {
		return fmt.Errorf("orders stock_released: %w", err)
	}
	return nil
}
