package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// An order sent back to quotation releases its stock by saga (apply credit plan 2 T8, ADR 0086): the order moves in its
// own transaction and publishes orders.order_reopened.v1; Inventory releases the hold in its own schema and answers
// inventory.order_stock_released.v1, and Dispatch withdraws a packed order's note in its own. The order waits for
// Inventory's answer before a confirm may run again. Each step holds the order row only (O); no money is written here.

// ReturnToQuotationCommand sends an order back to quotation because Token, the money that paid its token, was taken
// away and the person chose to take the order back. By is who did it.
type ReturnToQuotationCommand struct {
	TenantID tenant.ID
	OrderID  order.ID
	Token    order.TokenRef
	By       membership.ID
}

// ReturnToQuotationHandler moves the order under its own lock ([order.Order.ReturnToQuotation]): a confirmed or packed
// order asks for its stock release under a request id minted here.
type ReturnToQuotationHandler struct {
	orders       order.Repository
	now          func() time.Time
	newRequestID func() string
}

// NewReturnToQuotationHandler wires the handler. Every dependency is required.
func NewReturnToQuotationHandler(orders order.Repository, now func() time.Time, newRequestID func() string) ReturnToQuotationHandler {
	if orders == nil || now == nil || newRequestID == nil {
		panic("command: NewReturnToQuotationHandler requires the orders, a clock and a request id factory")
	}
	return ReturnToQuotationHandler{orders: orders, now: now, newRequestID: newRequestID}
}

// Handle reports whether the order went back: an order whose token is other money, or that is invoiced, is left alone.
func (h ReturnToQuotationHandler) Handle(ctx context.Context, cmd ReturnToQuotationCommand) (bool, error) {
	var moved bool
	err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		var err error
		moved, err = o.ReturnToQuotation(cmd.Token, h.newRequestID(), cmd.By, h.now().UTC())
		return moved, err
	})
	if err != nil {
		return false, fmt.Errorf("orders return_to_quotation: %w", err)
	}
	return moved, nil
}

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
