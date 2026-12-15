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
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerOpenInvoiceReceivable is the CI-stable handler name of the invoice's money step. DO NOT rename.
const HandlerOpenInvoiceReceivable = "orders.subscribers.OpenInvoiceReceivable"

// arch-test:idempotency-via-state-machine — the receivable row is the state: the step upserts it from the source rows
// under the customer's money lock, so a redelivery writes the same row and a later money write is never undone.

// InvoiceReceivableSubscriber is the money side of an invoice's issue: the issue is an order transaction, and the
// receivable (what the customer owes on the invoice) opens in its own money transaction on orders.invoice_issued.v1.
type InvoiceReceivableSubscriber struct {
	open command.OpenInvoiceReceivableHandler
}

// NewInvoiceReceivableSubscriber wires the subscriber.
func NewInvoiceReceivableSubscriber(open command.OpenInvoiceReceivableHandler) *InvoiceReceivableSubscriber {
	return &InvoiceReceivableSubscriber{open: open}
}

// Handle is the typed cqrs handler for `orders.invoice_issued.v1`. A malformed event never succeeds (dead-lettered for
// a person); anything else is infrastructure, tried again.
func (s *InvoiceReceivableSubscriber) Handle(ctx context.Context, evt *integrationevents.InvoiceIssuedV1) error {
	err := s.open.Handle(ctx, command.OpenInvoiceReceivableCommand{
		TenantID: tenant.ID(evt.TenantIDClaim.String()), InvoiceID: invoice.ID(evt.InvoiceID), OrderID: order.ID(evt.OrderID),
		CustomerLeadID: evt.CustomerLeadID, IssuedAt: evt.IssuedAtUTC,
		Author: invoice.Issuer{MembershipID: membership.ID(evt.IssuedByMembershipID), OperatorPersonID: evt.IssuedByOperatorPersonID},
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, invoice.ErrInvalid):
		return messaging.NonRetryable(fmt.Errorf("orders open invoice receivable: %w", err))
	default:
		return fmt.Errorf("orders open invoice receivable: %w", err)
	}
}

// InvoiceReceivableHandlers returns the invoice's money step (orders.invoice_issued.v1); a nil subscriber yields none.
// Not replay-safe yet: plan 2 Task 7 adds the held token's application to this step, and its ordering guard comes
// with it (the replay policy opts a handler in only once its guard exists).
func InvoiceReceivableHandlers(s *InvoiceReceivableSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{cqrs.NewEventHandler(HandlerOpenInvoiceReceivable, s.Handle)}
}
