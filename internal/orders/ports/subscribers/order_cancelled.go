package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerCancelCompensation is the CI-stable handler name. DO NOT rename.
const HandlerCancelCompensation = "orders.subscribers.CancelCompensation"

// arch-test:idempotency-via-dedup-ledger — orders.order_cancel_settlements holds one settlement per order, read under the
// customer's money lock before any step: a redelivered order_cancelled finds it and does nothing.

// CancelCompensationSubscriber is the money side of `orders.order_cancelled.v1` (the cancel saga, ADR 0063 §4, ADR
// 0086): the cancel's settlement, under the customer's money lock. A cancel at invoicing or after (before delivery)
// gets its cancellation note; the money on the order is kept as an advance or refunded, as the person chose on the
// cancel; the outcome is recorded once, settled or failed.
type CancelCompensationSubscriber struct {
	settle command.SettleOrderCancellationHandler
}

// NewCancelCompensationSubscriber wires the subscriber.
func NewCancelCompensationSubscriber(settle command.SettleOrderCancellationHandler) *CancelCompensationSubscriber {
	return &CancelCompensationSubscriber{settle: settle}
}

// Handle is the typed cqrs handler for `orders.order_cancelled.v1`. A malformed event (order.ErrInvalid) or an order
// that is not there (order.ErrNotFound) is never retried; a failed settlement is recorded by the command and acks.
func (h *CancelCompensationSubscriber) Handle(ctx context.Context, evt *integrationevents.OrderCancelledV1) error {
	cmd := command.SettleOrderCancellationCommand{
		TenantID:         tenant.ID(evt.TenantIDClaim.String()),
		OrderID:          order.ID(evt.OrderID),
		PriorState:       order.State(evt.PriorState),
		Reason:           evt.Reason,
		Money:            order.MoneyChoice(evt.Money),
		By:               membership.ID(evt.CancelledByMembership),
		OperatorPersonID: evt.CancelledByOperatorPersonID,
	}
	if r := evt.Refund; r != nil {
		cmd.Refund = &order.RefundInstruction{Method: r.Method, Reference: r.Reference, RefundedOn: r.RefundedOn}
	}
	err := h.settle.Handle(ctx, cmd)
	switch {
	case errors.Is(err, order.ErrInvalid), errors.Is(err, order.ErrNotFound):
		return messaging.NonRetryable(fmt.Errorf("orders cancel settlement: %w", err))
	case err != nil:
		return fmt.Errorf("orders cancel settlement: %w", err)
	}
	return nil
}
