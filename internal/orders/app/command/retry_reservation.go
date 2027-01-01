package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// RetryReservationCommand names the order whose stock is asked of Inventory again, and who asks.
type RetryReservationCommand struct {
	TenantID tenancy.ID
	OrderID  order.ID
	By       memberid.ID
}

// RetryReservationHandler asks Inventory again for the stock of an order that is short, still unanswered or holding
// stock that may no longer be sold. It takes the order's lock only; the event it records carries the lines and the request.
type RetryReservationHandler struct {
	orders       order.Repository
	newRequestID func() string
	stock        StockExpiryChecker
	now          func() time.Time
}

// NewRetryReservationHandler wires the handler; every dependency is required.
func NewRetryReservationHandler(orders order.Repository, newRequestID func() string, stock StockExpiryChecker, now func() time.Time) RetryReservationHandler {
	if orders == nil || newRequestID == nil || stock == nil || now == nil {
		panic("command: NewRetryReservationHandler requires every dependency")
	}
	return RetryReservationHandler{orders: orders, newRequestID: newRequestID, stock: stock, now: now}
}

// Handle asks again. An order that is not there is [order.ErrNotFound]; one with nothing to ask for again is
// [order.ErrStockNotShort].
func (h RetryReservationHandler) Handle(ctx context.Context, cmd RetryReservationCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("orders retry_reservation: %w: the company and the order are required", order.ErrInvalid)
	}
	// Asked before the order's lock: the answer is another module's read, on a connection of its own.
	unsellable, err := h.stock.HoldsUnsellableStock(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("orders retry_reservation: check held stock: %w", err)
	}
	err = h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		if err := o.RetryReservation(h.newRequestID(), cmd.By, h.now().UTC(), unsellable); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("orders retry_reservation: %w", err)
	}
	return nil
}
