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
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// CI-stable handler names of the cheque token. DO NOT rename.
const (
	HandlerTakeChequeToken   = "orders.subscribers.TakeChequeToken"
	HandlerReturnChequeToken = "orders.subscribers.ReturnChequeToken"
)

// arch-test:idempotency-via-state-machine — the order's state and its token ref decide: a redelivered take finds the
// order token_paid (or past it) and does nothing, a redelivered return finds no ref of that payment and does nothing.

// ChequeTokenSubscriber is the order's side of a cheque token: the money writers record a cleared line and a returned
// one, and the order takes or gives back its token in its own transaction.
type ChequeTokenSubscriber struct {
	take command.TakeChequeTokenHandler
	give command.ReturnChequeTokenHandler
}

// NewChequeTokenSubscriber wires the subscriber.
func NewChequeTokenSubscriber(take command.TakeChequeTokenHandler, give command.ReturnChequeTokenHandler) *ChequeTokenSubscriber {
	return &ChequeTokenSubscriber{take: take, give: give}
}

// HandleTake is the typed cqrs handler for `orders.order_paid_by_cheque.v1`.
func (s *ChequeTokenSubscriber) HandleTake(ctx context.Context, evt *integrationevents.OrderPaidByChequeV1) error {
	return chequeTokenError("take", s.take.Handle(ctx, command.TakeChequeTokenCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID), PaymentID: payment.ID(evt.PaymentID),
		ChequeID: evt.ChequeID, Presentation: evt.Presentation, By: membership.ID(evt.ByMembershipID),
	}))
}

// HandleReturn is the typed cqrs handler for `orders.cheque_payment_returned.v1`.
func (s *ChequeTokenSubscriber) HandleReturn(ctx context.Context, evt *integrationevents.ChequePaymentReturnedV1) error {
	return chequeTokenError("return", s.give.Handle(ctx, command.ReturnChequeTokenCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), OrderID: order.ID(evt.OrderID), PaymentID: payment.ID(evt.PaymentID),
		By: membership.ID(evt.ByMembershipID),
	}))
}

// chequeTokenError is a failed step as the router retries it: a malformed event (no payment, no member) or an order
// that does not exist never succeeds (dead-lettered for a person); anything else is infrastructure, tried again.
func chequeTokenError(step string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, order.ErrInvalid), errors.Is(err, order.ErrNotFound):
		return messaging.NonRetryable(fmt.Errorf("orders %s cheque token: %w", step, err))
	default:
		return fmt.Errorf("orders %s cheque token: %w", step, err)
	}
}
