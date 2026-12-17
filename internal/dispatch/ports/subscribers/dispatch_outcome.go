package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// CI-stable handler names of Dispatch's half of the dispatch saga (design X4E §2). DO NOT rename.
const (
	HandlerOrderDispatched      = "dispatch.subscribers.OrderDispatched"
	HandlerOrderDispatchRefused = "dispatch.subscribers.OrderDispatchRefused"
)

// arch-test:idempotency-via-state-machine — both handlers move the note only while it is dispatching AND its
// attempt id equals the event's (CompleteDispatch, FailDispatch): a redelivery, a repeated answer from the
// participants' ledgers and a late answer of an older attempt are no-ops. A failure of a reopened order's note also
// withdraws it (only a note whose pack is before the recorded reopen; a withdrawn note stays withdrawn on a redelivery).

// DispatchOutcomeSubscriber is Dispatch's initiator side of the dispatch saga: Orders is the hub and
// the only module Dispatch listens to; it answers how an attempt ended.
type DispatchOutcomeSubscriber struct {
	complete command.CompleteDispatchHandler
	fail     command.FailDispatchHandler
}

// NewDispatchOutcomeSubscriber wires the subscriber.
func NewDispatchOutcomeSubscriber(complete command.CompleteDispatchHandler, fail command.FailDispatchHandler) *DispatchOutcomeSubscriber {
	return &DispatchOutcomeSubscriber{complete: complete, fail: fail}
}

// HandleDispatched is the typed cqrs handler for `orders.order_dispatched.v1`: the goods left.
func (s *DispatchOutcomeSubscriber) HandleDispatched(ctx context.Context, evt *ordersevents.OrderDispatchedV1) error {
	if err := s.complete.Handle(ctx, command.CompleteDispatchCommand{
		TenantID:          tenant.ID(evt.TenantIDClaim.String()),
		ConsignmentNoteID: consignmentnote.ID(evt.ConsignmentNoteID.String()),
		AttemptID:         evt.AttemptID.String(),
	}); err != nil {
		return fmt.Errorf("dispatch order-dispatched: %w", err)
	}
	return nil
}

// HandleRefused is the typed cqrs handler for `orders.order_dispatch_refused.v1`: the attempt failed. A code
// outside the closed list is an error, never a made-up answer, and no retry can change it: straight to the dead letter.
func (s *DispatchOutcomeSubscriber) HandleRefused(ctx context.Context, evt *ordersevents.OrderDispatchRefusedV1) error {
	code, err := consignmentnote.ParseFailureCode(evt.Reason)
	if err != nil {
		return messaging.NonRetryable(fmt.Errorf("dispatch order-dispatch-refused: %w", err))
	}
	if err := s.fail.Handle(ctx, command.FailDispatchCommand{
		TenantID:          tenant.ID(evt.TenantIDClaim.String()),
		ConsignmentNoteID: consignmentnote.ID(evt.ConsignmentNoteID.String()),
		AttemptID:         evt.AttemptID.String(),
		Code:              code,
	}); err != nil {
		return fmt.Errorf("dispatch order-dispatch-refused: %w", err)
	}
	return nil
}

// DispatchOutcomeHandlers returns the two saga handlers; a nil subscriber yields none. Each is replay-safe: the
// note's own state and attempt id decide, so a late delivery of a timed-out step is always right.
func DispatchOutcomeHandlers(s *DispatchOutcomeSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderDispatched, s.HandleDispatched)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderDispatchRefused, s.HandleRefused)),
	}
}
