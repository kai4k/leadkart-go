package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// HandlerStockReleased is the CI-stable handler name. DO NOT rename.
const HandlerStockReleased = "orders.subscribers.StockReleased"

// arch-test:idempotency-via-state-machine — the order clears its stock release only when the answer names the release it
// waits for; a redelivered or stale answer finds another (or no) release and changes nothing.

// StockReleasedSubscriber is the order's side of the stock release an order sent back to quotation asked for: Inventory's
// answer ends the order's wait, so it may be confirmed again.
type StockReleasedSubscriber struct {
	released command.StockReleasedHandler
}

// NewStockReleasedSubscriber wires the subscriber.
func NewStockReleasedSubscriber(released command.StockReleasedHandler) *StockReleasedSubscriber {
	return &StockReleasedSubscriber{released: released}
}

// Handle is the typed cqrs handler for `inventory.order_stock_released.v1`.
func (s *StockReleasedSubscriber) Handle(ctx context.Context, evt *inventoryevents.OrderStockReleasedV1) error {
	err := s.released.Handle(ctx, command.StockReleasedCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID.String()), ReleaseRequestID: evt.ReleaseRequestID.String(),
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, order.ErrNotFound):
		// an answer for an order that does not exist never succeeds: dead-lettered for a person
		return messaging.NonRetryable(fmt.Errorf("orders stock-released: %w", err))
	default:
		return fmt.Errorf("orders stock-released: %w", err)
	}
}

// StockReleasedHandlers returns the stock-released handler; a nil subscriber yields none.
func StockReleasedHandlers(s *StockReleasedSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: the order clears only the release it still waits for, so a late answer is a no-op or the very answer
		// it waits for; a lost one leaves the order unable to confirm for good.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStockReleased, s.Handle)),
	}
}
