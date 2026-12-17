package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerApplyReceiptCancel is the CI-stable handler name. DO NOT rename.
const HandlerApplyReceiptCancel = "orders.subscribers.ApplyReceiptCancel"

// arch-test:idempotency-via-dedup-ledger — the order's step writes its outcome to orders.receipt_order_effects (keyed by
// the receipt) in the transaction that changes the order; a redelivery reads it under the order's lock and does nothing.

// ReceiptCancelledSubscriber is the order's side of a token receipt's cancel (the receipt-cancel saga): the person's
// choice for the order is applied in the order's own transaction, and how it ended is recorded.
type ReceiptCancelledSubscriber struct {
	apply command.ApplyReceiptCancelHandler
}

// NewReceiptCancelledSubscriber wires the subscriber.
func NewReceiptCancelledSubscriber(apply command.ApplyReceiptCancelHandler) *ReceiptCancelledSubscriber {
	return &ReceiptCancelledSubscriber{apply: apply}
}

// Handle is the typed cqrs handler for `orders.receipt_cancelled.v1`: a receipt of an order reaches the order; a plain
// receipt is not the step's. by_membership_id moves the order (an operator's session membership, F8); the author pair's
// operator person is named on an order cancel.
func (s *ReceiptCancelledSubscriber) Handle(ctx context.Context, evt *integrationevents.ReceiptCancelledV1) error {
	if evt.OrderID == "" {
		return nil
	}
	err := s.apply.Handle(ctx, command.ApplyReceiptCancelCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID), ReceiptID: receipt.ID(evt.ReceiptID), Reason: evt.Reason,
		By: membership.ID(evt.ByMembershipID), OperatorPersonID: evt.CancelledByOperatorPersonID,
		ForOrder: receipt.ForOrder{Choice: receipt.OrderChoice(evt.OrderChoice), Money: order.MoneyChoice(evt.Money),
			Refund: refundInstruction(evt.Refund), MoneySeenPaise: evt.MoneySeenPaise, OrderStateSeen: order.State(evt.OrderStateSeen)},
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, order.ErrInvalid), errors.Is(err, order.ErrNotFound):
		// an event of no order, or without its actor, never succeeds: dead-lettered for a person
		return messaging.NonRetryable(fmt.Errorf("orders receipt-cancelled: %w", err))
	default:
		return fmt.Errorf("orders receipt-cancelled: %w", err)
	}
}

// refundInstruction is the wire refund instruction as the order takes it, nil for none.
func refundInstruction(r *integrationevents.RefundInstruction) *order.RefundInstruction {
	if r == nil {
		return nil
	}
	return &order.RefundInstruction{Method: r.Method, Reference: r.Reference, RefundedOn: r.RefundedOn}
}

// ReceiptCancelledHandlers returns the order's step of a receipt cancel; a nil subscriber yields none.
func ReceiptCancelledHandlers(s *ReceiptCancelledSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: the ledger decides (a recorded step never runs again), and a late first delivery applies the choice
		// only while the order is as the person saw it (order_state_seen), else records failed (order moved on, money
		// changed) and takes only the cancelled receipt off the order.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerApplyReceiptCancel, s.Handle)),
	}
}
