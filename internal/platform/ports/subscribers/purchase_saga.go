package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// CI-stable handler names of the lead purchase saga (ADR 0086). DO NOT rename: a new name makes every processed message
// fresh against the inbox dedup table.
const (
	HandlerChargeAccountOnPurchaseRequested = "platform.subscribers.ChargeAccountOnPurchaseRequested"
	HandlerConfirmPurchaseOnCharged         = "platform.subscribers.ConfirmPurchaseOnCharged"
	HandlerFailPurchaseOnDeclined           = "platform.subscribers.FailPurchaseOnDeclined"
)

// arch-test:idempotency-via-state-machine — the three steps decide against what they hold: the account's ledger keeps one
// entry per purchase (a request answered before changes nothing and repeats the recorded answer, whatever staff changed since), and the
// lead's purchase moves pending to confirmed or failed once (the same answer again is a no-op, the opposite one an error).

// PurchaseSagaSubscriber is the platform's side of the lead purchase saga: the company's account answers a purchase
// request, and the lead settles on the answer. Each step is its own transaction on one aggregate.
type PurchaseSagaSubscriber struct {
	charge  command.ChargeAccountHandler
	confirm command.ConfirmPurchaseHandler
	fail    command.FailPurchaseHandler
}

// NewPurchaseSagaSubscriber wires the subscriber.
func NewPurchaseSagaSubscriber(charge command.ChargeAccountHandler, confirm command.ConfirmPurchaseHandler, fail command.FailPurchaseHandler) *PurchaseSagaSubscriber {
	return &PurchaseSagaSubscriber{charge: charge, confirm: confirm, fail: fail}
}

// HandleRequested is the typed cqrs handler for `platform.lead_purchase_requested.v1`: the account answers.
func (s *PurchaseSagaSubscriber) HandleRequested(ctx context.Context, evt *integrationevents.LeadPurchaseRequestedV1) error {
	err := s.charge.Handle(ctx, command.ChargeAccountCommand{
		PurchaseID: platformlead.PurchaseID(evt.PurchaseID), PlatformLeadID: platformlead.ID(evt.PlatformLeadID),
		TenantID: platformlead.TenantID(evt.TenantIDClaim.String()), ListPricePaisa: evt.ListPricePaisa,
	})
	return settleError("platform purchase-requested", err)
}

// HandleCharged is the typed cqrs handler for `platform.lead_purchase_charged.v1`: the lead confirms.
func (s *PurchaseSagaSubscriber) HandleCharged(ctx context.Context, evt *integrationevents.LeadPurchaseChargedV1) error {
	err := s.confirm.Handle(ctx, command.ConfirmPurchaseCommand{
		PlatformLeadID: platformlead.ID(evt.PlatformLeadID), PurchaseID: platformlead.PurchaseID(evt.PurchaseID),
		PricingMode: evt.PricingMode, AmountPaisa: evt.AmountPaisa,
	})
	return settleError("platform purchase-charged", err)
}

// HandleDeclined is the typed cqrs handler for `platform.lead_purchase_declined.v1`: the lead fails the purchase.
func (s *PurchaseSagaSubscriber) HandleDeclined(ctx context.Context, evt *integrationevents.LeadPurchaseDeclinedV1) error {
	err := s.fail.Handle(ctx, command.FailPurchaseCommand{
		PlatformLeadID: platformlead.ID(evt.PlatformLeadID), PurchaseID: platformlead.PurchaseID(evt.PurchaseID), Code: evt.Code,
	})
	return settleError("platform purchase-declined", err)
}

// settleError is what a step returns. A refusal that no retry can change (the opposite answer, a purchase or lead the
// event names that does not exist, a malformed event) dead-letters at once and stays visible; anything else is retried.
func settleError(step string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, platformlead.ErrPurchaseSettled), errors.Is(err, platformlead.ErrPurchaseNotFound),
		errors.Is(err, platformlead.ErrNotFound), errors.Is(err, platformlead.ErrInvalid), errors.Is(err, leadaccount.ErrInvalid):
		return messaging.NonRetryable(fmt.Errorf("%s: %w", step, err))
	}
	return fmt.Errorf("%s: %w", step, err)
}

// Handlers returns the saga's cqrs handlers.
//
// ReplaySafe, handler by handler (the dead-letter replay job may deliver a dead letter again hours late):
//
//   - ChargeAccountOnPurchaseRequested is NOT marked. It moves the company's allowance: the answer is decided by the
//     entitlement as it stands when the handler runs, so a late delivery would decide a request hours old against an
//     entitlement staff may have changed since. Its dead letter stays visible, and a person (or the buyer's "Try again")
//     sends the request again by id, which the ledger answers once.
//   - ConfirmPurchaseOnCharged is marked: it only applies the account's final answer to the purchase it names. Late or
//     early, the purchase moves pending to confirmed once; a purchase already confirmed is a no-op and one already failed
//     is an error, so the late event cannot leave wrong state.
//   - FailPurchaseOnDeclined is marked for the same reason: it applies the account's final decline, releasing the slot
//     once; a failed purchase is a no-op and a confirmed one an error.
func (s *PurchaseSagaSubscriber) Handlers() []cqrs.EventHandler {
	return []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerChargeAccountOnPurchaseRequested, s.HandleRequested),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerConfirmPurchaseOnCharged, s.HandleCharged)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerFailPurchaseOnDeclined, s.HandleDeclined)),
	}
}
