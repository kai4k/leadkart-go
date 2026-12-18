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
	// Replay-safe, for the log and for the inbox. The log: a chunk already in the ledger records
	// nothing, and a chunk older than the newest one recorded adds its counts without moving the
	// status back. The inbox: claims add a key once and resolve only OPEN rows, so a late claim never
	// reopens or rewrites a closed one; held rows have ids derived from their chunk, so a hold replayed
	// from the same chunk meets its own row and leaves a dismissed or resolved one as it is (never
	// re-added open); a retried row is applied only at the version its retry read; a
	// retry chunk's release carries ids derived from the chunk, so a receiving subscriber takes it once,
	// and it retries the released rows using the actor and the kinds the event carries (it does not
	// re-check the actor's permission now).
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
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOpeningPayablesImported, purchase.HandleOpeningPayablesImported)),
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

// OrdersHandlers returns the imports cqrs handlers of Orders' workbook kinds (orders.* chunk events).
// A nil subscriber (a test fixture that opts out) is skipped.
func OrdersHandlers(orders *OrdersChunksSubscriber) []cqrs.EventHandler {
	if orders == nil {
		return nil
	}
	// Replay-safe for the reasons of Handlers: the chunk ledger records a chunk once.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomerAccountsImported, orders.HandleCustomerAccountsImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOpeningReceivablesImported, orders.HandleOpeningReceivablesImported)),
	}
}

// CRMHandlers returns the imports cqrs handlers of CRM's workbook kind (crm.customers_imported.v1 →
// crm.events). A nil subscriber (a test fixture that opts out) is skipped. Replay-safe for the reasons
// of Handlers: the chunk ledger takes a chunk once.
func CRMHandlers(crm *CRMChunksSubscriber) []cqrs.EventHandler {
	if crm == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerCustomersImported, crm.HandleCustomersImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadsImported, crm.HandleLeadsImported)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLeadFollowUpsImported, crm.HandleFollowUpsImported)),
	}
}
