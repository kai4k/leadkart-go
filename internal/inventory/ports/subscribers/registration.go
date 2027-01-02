package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// Idempotent by router-middleware: the cqrs handlers built here are
// registered via messaging.Router.AddCqrsHandler, which attaches
// IdempotencyMiddleware to every handler; per-handler idempotency strategy is
// documented at each subscriber (reserve = ledger precheck; release =
// outstanding-ledger no-op).

// Handlers returns the Inventory in-module cqrs handlers — cross-module
// consumers of the Orders lifecycle (true-hold reservation, ADR 0063 §4). Each
// arg may be nil in test fixtures that opt out; nils are skipped. The shipment
// of the hold is NOT a pack handler: the dispatch saga's Inventory step does it when
// the goods leave (ADR 0086), and `orders.order_packed.v1` no longer touches stock.
//
// Post-cqrs (ADR 0067): the EventProcessor derives each handler's subscribe
// topic from the event alias (orders.order_*.v1 → orders.events), so this takes
// no topic strings. policyChanged is the cross-module consumer of
// companysettings.events that keeps the replica of the company commerce policy
// current (ADR 0070).
func Handlers(
	reserve *ReserveStockSubscriber,
	release *ReleaseStockSubscriber,
	policyChanged *PolicyChangedSubscriber,
	heldReleased *HeldRowsReleasedSubscriber,
	dispatchStarted *OrderDispatchStartedSubscriber,
	receiptRecorded *GoodsReceiptRecordedSubscriber,
	noteRecorded *DebitNoteRecordedSubscriber,
	noteCancelled *DebitNoteCancelledSubscriber,
	cancelRequested *GoodsReceiptCancelRequestedSubscriber,
	salesReturn *SalesReturnRequestedSubscriber,
	returnReversal *SalesReturnReversalRequestedSubscriber,
	abandoned *StockRequestAbandonedSubscriber,
	reversalAbandoned *SalesReturnReversalAbandonedSubscriber,
) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if reserve != nil {
		handlers = append(handlers, cqrs.NewEventHandler(HandlerReserveStock, reserve.Handle),
			cqrs.NewEventHandler(HandlerReserveStockOnRetry, reserve.HandleRetried))
	}
	if release != nil {
		// Replay-safe: a release only follows a cancellation, cancellation is terminal, and the
		// release drains only what is still held (nothing held, nothing to do). A late run is
		// therefore always right, and a lost one leaves a cancelled order holding stock for
		// good (no route releases a hold).
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReleaseStock, release.Handle)))
		// Replay-safe (apply credit plan 2 T8, F6): the release of an order sent back to quotation is decided once per
		// release request, and in the same transaction voids the confirm's reserve that has not run, so a late reserve
		// holds nothing; a late release drains only what is still held. A lost one leaves the order unable to confirm.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReleaseOnOrderReopened, release.HandleReopened)))
	}
	if policyChanged != nil {
		// Replay-safe: the replica stores a policy only when its version is newer than
		// the stored one, so a late delivery is a no-op or an improvement, never a step back.
		handlers = append(handlers,
			messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPolicyChanged, policyChanged.Handle)),
			messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPolicyRepublished, policyChanged.HandleRepublished)))
	}
	if heldReleased != nil {
		// Replay-safe: a released row lands under its source key (a key landed meanwhile is
		// already_there) and the import log settles each row at the version it was read at, so a
		// late delivery lands what is still owed and nothing twice; the chunk id is derived from the release.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerHeldRowsReleased, heldReleased.Handle)))
	}
	// The saga requests (design X4E): each is decided once in the request ledger, so a late run is always
	// right: it answers again what was decided, or decides what nothing had, and a lost one leaves a
	// Pending order, receipt or note waiting for good.
	if dispatchStarted != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerOrderDispatchStarted, dispatchStarted.Handle)))
	}
	if receiptRecorded != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerGoodsReceiptRecorded, receiptRecorded.Handle)))
	}
	if noteRecorded != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerDebitNoteRecorded, noteRecorded.Handle)))
	}
	if noteCancelled != nil {
		// A lost one leaves the returned units out of stock for good; the ledger keeps a late one from counting twice.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerDebitNoteCancelled, noteCancelled.Handle)))
	}
	if abandoned != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerStockRequestAbandoned, abandoned.Handle)))
	}
	if reversalAbandoned != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerSalesReturnReversalAbandoned, reversalAbandoned.Handle)))
	}
	if cancelRequested != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerGoodsReceiptCancelRequested, cancelRequested.Handle)))
	}
	if salesReturn != nil {
		// A lost one leaves returned goods out of stock for good; the ledger keeps a late one from counting twice.
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerSalesReturnRequested, salesReturn.Handle)))
	}
	if returnReversal != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerSalesReturnReversalRequested, returnReversal.Handle)))
	}
	return handlers
}

// MakerRelinkHandlers returns the cqrs handlers of the maker relink (purchase.suppliers_imported.v1 and Inventory's own import chunks → the
// products waiting on a landed supplier get their maker). A nil subscriber is skipped.
func MakerRelinkHandlers(sub *MakerRelinkSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: a link clears the product's wait with its maker, so a late delivery finds nothing
	// waiting, or links a product that waited all along, and a lost one leaves a product without its maker.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMakerRelink, sub.Handle)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMakerRelinkProducts, sub.HandleProductsRegistered)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMakerRelinkBatches, sub.HandleBatchesRegistered)),
	}
}
