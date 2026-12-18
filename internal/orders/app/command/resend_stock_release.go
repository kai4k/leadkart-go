package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ResendStockReleaseCommand names the order whose stock release is asked of Inventory again.
type ResendStockReleaseCommand struct {
	TenantID tenant.ID
	OrderID  order.ID
}

// ResendStockReleaseHandler is "Try again" of a stalled stock release (ADR 0086 section 5): the order asks Inventory
// again under the release request the return to quotation made, with the facts of the first ask, and restarts its stall
// clock. Inventory decides each release request once and answers a repeat from its row, so a late first answer and this
// one release the stock once. The permission is the cancel's (orders.manage), checked at the HTTP edge.
type ResendStockReleaseHandler struct {
	orders order.Repository
	now    func() time.Time
}

// NewResendStockReleaseHandler wires the handler; every dependency is required.
func NewResendStockReleaseHandler(orders order.Repository, now func() time.Time) ResendStockReleaseHandler {
	if orders == nil || now == nil {
		panic("command: NewResendStockReleaseHandler requires every dependency")
	}
	return ResendStockReleaseHandler{orders: orders, now: now}
}

// Handle asks again. An order that is not there is [order.ErrNotFound]; one that waits for no release is
// [ErrNothingPending].
func (h ResendStockReleaseHandler) Handle(ctx context.Context, cmd ResendStockReleaseCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("orders resend_stock_release: %w: the company and the order are required", order.ErrInvalid)
	}
	err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		if err := o.ResendStockRelease(h.now()); err != nil {
			if errors.Is(err, order.ErrNoStockReleasePending) {
				return false, ErrNothingPending
			}
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("orders resend_stock_release: %w", err)
	}
	return nil
}
