package subscribers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerWithdrawOnOrderReopened is the CI-stable handler name. DO NOT rename.
const HandlerWithdrawOnOrderReopened = "dispatch.subscribers.WithdrawOnOrderReopened"

// arch-test:idempotency-via-state-machine — the withdraw moves only a pending or dispatch_failed note whose pack is
// before the reopen, and the reopen record keeps the later time: a redelivery finds the note withdrawn (or of a later
// pack) and the record unchanged.

// OrderReopenedSubscriber is Dispatch's reaction to an order sent back to quotation while packed
// (orders.order_reopened.v1, apply credit plan 2 T8): the order's note is withdrawn in Dispatch's own schema, so a
// pending note never waits as if the order were still packed. An order reopened from confirmed had no note: nothing to do.
type OrderReopenedSubscriber struct {
	withdraw command.WithdrawForReopenHandler
}

// NewOrderReopenedSubscriber wires the subscriber.
func NewOrderReopenedSubscriber(withdraw command.WithdrawForReopenHandler) *OrderReopenedSubscriber {
	return &OrderReopenedSubscriber{withdraw: withdraw}
}

// Handle is the typed cqrs handler for `orders.order_reopened.v1`.
func (h *OrderReopenedSubscriber) Handle(ctx context.Context, evt *ordersevents.OrderReopenedV1) error {
	if evt.PriorState != "packed" {
		return nil // reopened before a pack: no note was ever made for it
	}
	if strings.TrimSpace(evt.OrderID) == "" || evt.TenantIDClaim == uuid.Nil || evt.ReopenedAtUTC.IsZero() {
		return messaging.NonRetryable(errors.New("dispatch subscribers: order_reopened envelope missing tenant_id, order_id or reopened_at_utc"))
	}
	_, err := h.withdraw.Handle(ctx, command.WithdrawForReopenCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: consignmentnote.OrderID(evt.OrderID), ReopenedAt: evt.ReopenedAtUTC.UTC(),
		By: membership.ID(evt.ByMembershipID),
	})
	if err != nil {
		return fmt.Errorf("dispatch order-reopened: %w", err)
	}
	return nil
}

// OrderReopenedHandlers returns the withdraw's handler; a nil subscriber yields none.
func OrderReopenedHandlers(s *OrderReopenedSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe (F7, F12): the withdraw decides by the note's pack time, so a late reopen keeps the note of a later
		// pack, and a lost one leaves a packed order's stale note pending as if it were still packed.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerWithdrawOnOrderReopened, s.Handle)),
	}
}
