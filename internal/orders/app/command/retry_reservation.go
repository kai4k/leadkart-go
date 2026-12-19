package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// RetryReservationCommand names the short order whose stock is asked of Inventory again, and who asks.
type RetryReservationCommand struct {
	TenantID tenant.ID
	OrderID  order.ID
	By       membership.ID
}

// RetryReservationHandler asks Inventory again for the stock of a short order, typically after goods came in. It takes
// the order's lock only; the event it records carries the lines and the new request.
type RetryReservationHandler struct {
	orders       order.Repository
	newRequestID func() string
	now          func() time.Time
}

// NewRetryReservationHandler wires the handler; every dependency is required.
func NewRetryReservationHandler(orders order.Repository, newRequestID func() string, now func() time.Time) RetryReservationHandler {
	if orders == nil || newRequestID == nil || now == nil {
		panic("command: NewRetryReservationHandler requires every dependency")
	}
	return RetryReservationHandler{orders: orders, newRequestID: newRequestID, now: now}
}

// Handle asks again. An order that is not there is [order.ErrNotFound]; one that is not confirmed and short is
// [order.ErrStockNotShort].
func (h RetryReservationHandler) Handle(ctx context.Context, cmd RetryReservationCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("orders retry_reservation: %w: the company and the order are required", order.ErrInvalid)
	}
	err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		if err := o.RetryReservation(h.newRequestID(), cmd.By, h.now().UTC()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("orders retry_reservation: %w", err)
	}
	return nil
}
