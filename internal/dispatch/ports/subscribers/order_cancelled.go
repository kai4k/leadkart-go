package subscribers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerOrderCancelled is the CI-stable handler name. DO NOT rename.
const HandlerOrderCancelled = "dispatch.subscribers.OrderCancelled"

// arch-test:idempotency-via-state-machine — CancelForOrder is self-idempotent
// (failed → failed is a no-op), and a cancel that finds no note at a state with no note to wait for is recorded once
// (a recorded cancel is kept), so at-least-once replays converge.

// priorStatesWithConsignment are the order states (wire strings from
// orders.order_cancelled.v1 — the event IS the cross-module contract, dispatch
// never imports orders/domain) at which a consignment slot exists or is being
// minted. For these the handler retries until the slot is visible; for earlier
// states the cancel is recorded and the event acks.
var priorStatesWithConsignment = map[string]bool{
	"packed":     true,
	"invoiced":   true,
	"dispatched": true,
}

// OrderCancelledSubscriber is Dispatch's compensation for
// `orders.order_cancelled.v1` (ADR 0063 §4): fail the consignment (a dispatching
// one included) so the warehouse pulls it from the carrier flow. A consignment already DELIVERED is
// a genuine business conflict (goods handed over, order cancelled) — that
// errors → retry → durable DLQ, which is correct: a human must resolve it. An order cancelled before its note exists
// (a reopened order back at quotation whose first pack's note is still on its way) has its cancel recorded, so that
// note lands failed (apply credit plan 2 T8 review minor 3).
type OrderCancelledSubscriber struct {
	cancel command.CancelForOrderHandler
	log    *slog.Logger
}

// NewOrderCancelledSubscriber wires the subscriber. log is required.
func NewOrderCancelledSubscriber(cancel command.CancelForOrderHandler, log *slog.Logger) *OrderCancelledSubscriber {
	if log == nil {
		panic("subscribers: NewOrderCancelledSubscriber log required")
	}
	return &OrderCancelledSubscriber{cancel: cancel, log: log}
}

// Handle is the typed cqrs handler for `orders.order_cancelled.v1`.
func (h *OrderCancelledSubscriber) Handle(ctx context.Context, evt *ordersevents.OrderCancelledV1) error {
	out, err := h.cancel.Handle(ctx, command.CancelForOrderCommand{
		TenantID:     tenant.ID(evt.TenantIDClaim.String()),
		OrderID:      consignmentnote.OrderID(evt.OrderID),
		Reason:       evt.Reason,
		CancelledBy:  membership.ID(evt.CancelledByMembership),
		CancelledAt:  evt.CancelledAtUTC.UTC(),
		NoteExpected: priorStatesWithConsignment[evt.PriorState],
	})
	if errors.Is(err, consignmentnote.ErrNotFound) {
		// PriorState says the slot exists or is in flight (the
		// order_packed ingestor mints it) — retry until visible.
		return fmt.Errorf("dispatch order-cancelled: consignment not yet visible for order %s: %w", evt.OrderID, err)
	}
	if err != nil {
		return fmt.Errorf("dispatch order-cancelled: cancel the consignment: %w", err)
	}
	if out.ConsignmentNoteID != "" {
		h.log.InfoContext(ctx, "dispatch: consignment failed on order cancellation",
			"order_id", evt.OrderID, "consignment_note_id", out.ConsignmentNoteID.String())
	}
	return nil
}
