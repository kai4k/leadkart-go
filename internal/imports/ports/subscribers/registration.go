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

// InventoryHandlers returns the cqrs handlers of Inventory's catalogue-import chunks
// (inventory.products_imported.v1 and inventory.batches_imported.v1 → inventory.events). A nil
// subscriber is skipped. Replay-safe as [Handlers].
func InventoryHandlers(inventory *InventoryChunksSubscriber) []cqrs.EventHandler {
	if inventory == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerProductsImported, inventory.HandleProductsImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerBatchesImported, inventory.HandleBatchesImported)),
	}
}
