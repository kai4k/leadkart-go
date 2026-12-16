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

// CI-stable handler names of the token saga. DO NOT rename.
const (
	HandlerAcceptTokenReceipt = "orders.subscribers.AcceptTokenReceipt"
	HandlerHoldEarmark        = "orders.subscribers.HoldEarmark"
	HandlerReleaseEarmark     = "orders.subscribers.ReleaseEarmark"
)

// arch-test:idempotency-via-state-machine — the order's token ref and the receipt's earmark decide: a redelivered
// receipt answers accepted again (the order holds it) or nothing (the receipt was released), a redelivered acceptance
// finds the receipt held or applied, a redelivered refusal finds it released (only a pending receipt is released).

// TokenSagaSubscriber carries a token receipt between the money and the order (a token is a receipt earmarked to its
// order): the order answers a receipt recorded for it, and the money side holds or releases the receipt on the answer.
// Each step is one transaction of one aggregate.
type TokenSagaSubscriber struct {
	accept  command.AcceptTokenReceiptHandler
	hold    command.HoldEarmarkHandler
	release command.ReleaseEarmarkHandler
}

// NewTokenSagaSubscriber wires the subscriber.
func NewTokenSagaSubscriber(accept command.AcceptTokenReceiptHandler, hold command.HoldEarmarkHandler, release command.ReleaseEarmarkHandler) *TokenSagaSubscriber {
	return &TokenSagaSubscriber{accept: accept, hold: hold, release: release}
}

// HandleReceiptRecorded is the typed cqrs handler for `orders.receipt_recorded.v1`: a receipt for an order goes to the
// order; any other receipt is not the saga's.
func (s *TokenSagaSubscriber) HandleReceiptRecorded(ctx context.Context, evt *integrationevents.ReceiptRecordedV1) error {
	if evt.OrderID == "" {
		return nil
	}
	return tokenSagaError("accept", s.accept.Handle(ctx, command.AcceptTokenReceiptCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID), ReceiptID: receipt.ID(evt.ReceiptID),
		By: membership.ID(evt.RecordedByMembershipID),
	}))
}

// HandleAccepted is the typed cqrs handler for `orders.order_token_accepted.v1`.
func (s *TokenSagaSubscriber) HandleAccepted(ctx context.Context, evt *integrationevents.OrderTokenAcceptedV1) error {
	return tokenSagaError("hold", s.hold.Handle(ctx, command.HoldEarmarkCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID), ReceiptID: receipt.ID(evt.ReceiptID),
	}))
}

// HandleRefused is the typed cqrs handler for `orders.order_token_refused.v1`.
func (s *TokenSagaSubscriber) HandleRefused(ctx context.Context, evt *integrationevents.OrderTokenRefusedV1) error {
	return tokenSagaError("release", s.release.Handle(ctx, command.ReleaseEarmarkCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID), ReceiptID: receipt.ID(evt.ReceiptID),
		Reason: receipt.ReleaseReason(evt.Reason),
	}))
}

// tokenSagaError is a failed step as the router retries it: a malformed event (no member, a receipt or order that is
// not there, a receipt of another order, an unknown reason) never succeeds (dead-lettered for a person); anything else
// is infrastructure, tried again. A refusal is no error: the order answers it by event.
func tokenSagaError(step string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, order.ErrInvalid), errors.Is(err, order.ErrNotFound), errors.Is(err, receipt.ErrInvalid), errors.Is(err, receipt.ErrNotFound):
		return messaging.NonRetryable(fmt.Errorf("orders token saga %s: %w", step, err))
	default:
		return fmt.Errorf("orders token saga %s: %w", step, err)
	}
}

// TokenSagaHandlers returns the token saga's three handlers (orders.receipt_recorded.v1, orders.order_token_accepted.v1
// and orders.order_token_refused.v1); a nil subscriber yields none.
func TokenSagaHandlers(s *TokenSagaSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: under the order's lock the order takes the receipt only while the receipt is still pending, and
		// answers accepted again for the ref it holds, so a late delivery never takes a token whose money was released.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerAcceptTokenReceipt, s.HandleReceiptRecorded)),
		// Replay-safe: only a pending receipt is held and only a held one applied, each under its row lock.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerHoldEarmark, s.HandleAccepted)),
		// Replay-safe: only a pending receipt is released, so a late refusal never undoes an acceptance.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReleaseEarmark, s.HandleRefused)),
	}
}
