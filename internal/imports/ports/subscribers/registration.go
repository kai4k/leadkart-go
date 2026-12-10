package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// arch-test:idempotency-via-router-middleware — the cqrs handlers built here are registered via
// messaging.Router.AddCqrsHandler, which attaches IdempotencyMiddleware to every handler; per-handler
// idempotency strategy is documented at each subscriber.

// Handlers returns the imports cqrs handlers. A nil subscriber (a test fixture that opts out) is
// skipped. The EventProcessor derives each handler's topic from the event alias
// (identity.members_imported.v1 → identity.events), so this takes no topic strings.
func Handlers(identity *IdentityChunksSubscriber) []cqrs.EventHandler {
	if identity == nil {
		return nil
	}
	// Replay-safe: a chunk already in the ledger records nothing, and a chunk older than the newest
	// one recorded adds its counts without moving the status back, so a late delivery is harmless.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMembersImported, identity.HandleMembersImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMemberImportRefused, identity.HandleMemberImportRefused)),
	}
}

// PurchaseHandlers returns the imports cqrs handlers of Purchase's workbook kinds (purchase.* chunk
// events). A nil subscriber (a test fixture that opts out) is skipped.
func PurchaseHandlers(purchase *PurchaseChunksSubscriber) []cqrs.EventHandler {
	if purchase == nil {
		return nil
	}
	// Replay-safe for the reasons of Handlers: the chunk ledger records a chunk once.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerSuppliersImported, purchase.HandleSuppliersImported)),
	}
}

// OrdersHandlers returns the imports cqrs handlers of Orders' workbook kinds (orders.* chunk events).
// A nil subscriber (a test fixture that opts out) is skipped.
func OrdersHandlers(orders *OrdersChunksSubscriber) []cqrs.EventHandler {
	if orders == nil {
		return nil
	}
	// Replay-safe for the reasons of Handlers: the chunk ledger records a chunk once.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerAccountsImported, orders.HandleCustomerAccountsImported)),
	}
}
