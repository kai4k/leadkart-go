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

// CI-stable handler names. DO NOT rename.
const (
	HandlerCustomerReturnReversed        = "orders.subscribers.CustomerReturnReversed"
	HandlerCustomerReturnReversalRefused = "orders.subscribers.CustomerReturnReversalRefused"
)

// Idempotent by state: only the attempt still waiting is answered; a repeat finds none and changes nothing.

// CreditNoteReversalSubscriber is the credit note's side of taking its returned goods out of stock again.
type CreditNoteReversalSubscriber struct {
	finish command.FinishCreditNoteReversalHandler
	refuse command.RefuseCreditNoteReversalHandler
}

// NewCreditNoteReversalSubscriber wires the subscriber.
func NewCreditNoteReversalSubscriber(finish command.FinishCreditNoteReversalHandler, refuse command.RefuseCreditNoteReversalHandler) *CreditNoteReversalSubscriber {
	return &CreditNoteReversalSubscriber{finish: finish, refuse: refuse}
}

// HandleReversed is the typed cqrs handler for `inventory.customer_return_reversed.v1`.
func (s *CreditNoteReversalSubscriber) HandleReversed(ctx context.Context, evt *inventoryevents.CustomerReturnReversedV1) error {
	return reversalAnswered("orders customer-return-reversed", s.finish.Handle(ctx, command.CreditNoteReversalAnswerCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), CreditNoteID: creditnote.ID(evt.CreditNoteID.String()), RequestID: evt.RequestID.String(),
	}))
}

// HandleRefused is the typed cqrs handler for `inventory.customer_return_reversal_refused.v1`.
func (s *CreditNoteReversalSubscriber) HandleRefused(ctx context.Context, evt *inventoryevents.CustomerReturnReversalRefusedV1) error {
	return reversalAnswered("orders customer-return-reversal-refused", s.refuse.Handle(ctx, command.CreditNoteReversalAnswerCommand{
		TenantID: tenancy.ID(evt.TenantIDClaim.String()), CreditNoteID: creditnote.ID(evt.CreditNoteID.String()), RequestID: evt.RequestID.String(),
		Refusal: evt.Reason,
	}))
}

// reversalAnswered dead-letters an answer about a note that is not there: it never succeeds.
func reversalAnswered(who string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, creditnote.ErrNotFound):
		return messaging.NonRetryable(fmt.Errorf("%s: %w", who, err))
	default:
		return fmt.Errorf("%s: %w", who, err)
	}
}

// CreditNoteReversalHandlers returns both answers' handlers; a nil subscriber yields none.
func CreditNoteReversalHandlers(s *CreditNoteReversalSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		// Replay-safe: see the file comment; a lost answer leaves the note reading "waiting".
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerReturnReversed, s.HandleReversed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerReturnReversalRefused, s.HandleRefused)),
	}
}
