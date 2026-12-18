package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// arch-test:idempotency-via-router-middleware — wire-up file only; the cqrs
// handlers it builds are registered via messaging.Router.AddCqrsHandler, which
// attaches IdempotencyMiddleware to every handler, so dedup happens at the
// router layer before any Handle runs.

// Handlers returns the Platform in-module cqrs handlers. Each argument may be nil in
// test fixtures that opt out — nils are skipped.
//
// Post-cqrs (ADR 0067): topic routing is derived from the event alias by the
// EventProcessor (identity.* → identity.events), so this no longer takes a
// topic string. The composition root registers each handler via
// messaging.Router.AddCqrsHandler.
func Handlers(ingest *TenantRegisteredIngestor, rename *TenantProfileUpdatedIngestor, purchases *PurchaseSagaSubscriber, dnc *UnlistLeadOnDoNotContact) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if ingest != nil {
		// idempotent (an account that exists is a no-op), so a dead letter may be replayed at any time
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerInitialiseLeadAccount, ingest.Handle)))
	}
	if rename != nil {
		handlers = append(handlers, cqrs.NewEventHandler(HandlerRenameLeadAccount, rename.Handle))
	}
	if purchases != nil {
		handlers = append(handlers, purchases.Handlers()...)
	}
	if dnc != nil {
		// idempotent (an unlisted lead is a no-op)
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerUnlistLeadOnDoNotContact, dnc.Handle)))
	}
	return handlers
}
