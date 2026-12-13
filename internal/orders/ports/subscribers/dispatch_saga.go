package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// CI-stable handler names of Orders' half of the dispatch saga (design X4E §2). DO NOT rename.
const (
	HandlerDispatchRequested     = "orders.subscribers.DispatchRequested"
	HandlerOrderStockShipped     = "orders.subscribers.OrderStockShipped"
	HandlerOrderStockShipRefused = "orders.subscribers.OrderStockShipRefused"
)

// arch-test:idempotency-via-dedup-ledger — every handler here decides against orders.dispatch_requests,
// keyed by the attempt id and written in the same transaction as the order's change and the reply: a
// request already in the ledger is answered again from it and changes nothing, so a redelivery or a
// stale request (refused earlier, redelivered after the order was invoiced) is never accepted late.

// DispatchSagaSubscriber is Orders' participant of the dispatch saga: it answers Dispatch's request
// and applies Inventory's answer to the order.
type DispatchSagaSubscriber struct {
	start   command.StartDispatchHandler
	confirm command.ConfirmDispatchHandler
	reverse command.ReverseDispatchHandler
}

// NewDispatchSagaSubscriber wires the subscriber.
func NewDispatchSagaSubscriber(start command.StartDispatchHandler, confirm command.ConfirmDispatchHandler,
	reverse command.ReverseDispatchHandler,
) *DispatchSagaSubscriber {
	return &DispatchSagaSubscriber{start: start, confirm: confirm, reverse: reverse}
}

// HandleRequested is the typed cqrs handler for `dispatch.consignment_dispatch_requested.v1`.
func (s *DispatchSagaSubscriber) HandleRequested(ctx context.Context, evt *dispatchevents.ConsignmentDispatchRequestedV1) error {
	if err := s.start.Handle(ctx, command.StartDispatchCommand{
		TenantID:          tenant.ID(evt.TenantIDClaim.String()),
		AttemptID:         dispatchrequest.ID(evt.AttemptID.String()),
		OrderID:           order.ID(evt.OrderID.String()),
		ConsignmentNoteID: evt.ConsignmentNoteID.String(),
		RequestedBy:       membership.ID(evt.RequestedByMembership.String()),
	}); err != nil {
		return fmt.Errorf("orders dispatch-requested: %w", err)
	}
	return nil
}

// HandleShipped is the typed cqrs handler for `inventory.order_stock_shipped.v1`.
func (s *DispatchSagaSubscriber) HandleShipped(ctx context.Context, evt *inventoryevents.OrderStockShippedV1) error {
	if err := s.confirm.Handle(ctx, command.ConfirmDispatchCommand{
		TenantID:  tenant.ID(evt.TenantIDClaim.String()),
		AttemptID: dispatchrequest.ID(evt.AttemptID.String()),
	}); err != nil {
		return fmt.Errorf("orders order-stock-shipped: %w", err)
	}
	return nil
}

// HandleShipRefused is the typed cqrs handler for `inventory.order_stock_ship_refused.v1`.
func (s *DispatchSagaSubscriber) HandleShipRefused(ctx context.Context, evt *inventoryevents.OrderStockShipRefusedV1) error {
	reason, err := dispatchrequest.ParseReason(evt.Reason) // a code outside the closed list is an error, never a made-up answer, and no retry can change it: straight to the dead letter
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("orders order-stock-ship-refused: %w", err))
	}
	if err := s.reverse.Handle(ctx, command.ReverseDispatchCommand{
		TenantID:  tenant.ID(evt.TenantIDClaim.String()),
		AttemptID: dispatchrequest.ID(evt.AttemptID.String()),
		Reason:    reason,
	}); err != nil {
		return fmt.Errorf("orders order-stock-ship-refused: %w", err)
	}
	return nil
}

// DispatchSagaHandlers returns the three saga handlers; a nil subscriber yields none. Each is replay-safe:
// the ledger has decided or nothing has, so a late delivery of a timed-out step is always right.
func DispatchSagaHandlers(s *DispatchSagaSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerDispatchRequested, s.HandleRequested)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderStockShipped, s.HandleShipped)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderStockShipRefused, s.HandleShipRefused)),
	}
}
