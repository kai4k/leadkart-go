package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
)

// HandlerCustomerReturnReceived is the CI-stable handler name. DO NOT rename.
const HandlerCustomerReturnReceived = "orders.subscribers.CustomerReturnReceived"

// Idempotent by state: the note records the first answer only; a redelivered one changes nothing.

// CustomerReturnReceivedSubscriber is the credit note's side of the goods it takes back: Inventory's answer ends the
// note's wait.
type CustomerReturnReceivedSubscriber struct {
	restocked command.MarkRestockedHandler
}

// NewCustomerReturnReceivedSubscriber wires the subscriber.
func NewCustomerReturnReceivedSubscriber(restocked command.MarkRestockedHandler) *CustomerReturnReceivedSubscriber {
	return &CustomerReturnReceivedSubscriber{restocked: restocked}
}

// Handle is the typed cqrs handler for `inventory.customer_return_received.v1`.
func (s *CustomerReturnReceivedSubscriber) Handle(ctx context.Context, evt *inventoryevents.CustomerReturnReceivedV1) error {
	err := s.restocked.Handle(ctx, command.MarkRestockedCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), CreditNoteID: creditnote.ID(evt.CreditNoteID.String()),
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, creditnote.ErrNotFound):
		// an answer for a note that waits for no goods never succeeds: dead-lettered for a person
		return messaging.NonRetryable(fmt.Errorf("orders customer-return-received: %w", err))
	default:
		return fmt.Errorf("orders customer-return-received: %w", err)
	}
}

// CustomerReturnReceivedHandlers returns the return-received handler; a nil subscriber yields none.
func CustomerReturnReceivedHandlers(s *CustomerReturnReceivedSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: a repeat finds the note already restocked; a lost one leaves it reading "waiting" until a person
		// tries again.
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerReturnReceived, s.Handle)),
	}
}
