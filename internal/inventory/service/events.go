package service

import (
	"log/slog"
	"slices"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

// NewEventHandlers wires what Inventory does when an event arrives. Cross-module consumers of the Orders
// lifecycle keep stock holds honest (oversell prevention):
//
//	orders.order_confirmed.v1 → reserve FEFO stock (guard: available)
//	orders.order_cancelled.v1 → release the hold if still held
//	orders.order_reopened.v1  → release the hold once per request, void a reserve not yet run, answer orders
//
// and the three saga requests, each answered by event: orders.order_dispatch_started.v1 ships the hold,
// purchase.goods_receipt_recorded.v1 takes the receipt's stock in, purchase.debit_note_recorded.v1 returns the
// note's units to the maker (purchase.debit_note_cancelled.v1 takes them back).
//
// The hold is shipped (release + outbound) by Inventory's saga step when Orders starts the dispatch, not by
// the pack (ADR 0086); the pack no longer touches stock. The StockMovementRepository doubles as the
// ReservationLedger (the outstanding-by-batch reads driving release).
func NewEventHandlers(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours, rescan command.ExpiryRescanEnqueuer, logger *slog.Logger) []cqrs.EventHandler {
	now := time.Now
	inventoryBatchRepo := adapters.NewBatchRepository(pool, tx)
	inventoryMovementRepo := adapters.NewStockMovementRepository(pool, tx)
	inventoryOutbox := adapters.NewOutboxEnqueuer()
	newStockMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	// The company expiry rule is read from the Inventory replica of the policy.
	inventoryPolicyReplica := adapters.NewPolicyReplicaRepository(pool, tx)
	// The saga requests (design X4E): Orders and Purchase ask by event, each request is decided once in
	// inventory.stock_requests together with its effect and its reply, in one tenant transaction. An order's reserve
	// is decided there too, by the confirm's reservation request (apply credit plan 2 T8).
	inventoryRequests := adapters.NewStockRequestRepository(pool, tx)
	inventoryReserve := command.NewReserveOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryRequests, inventoryOutbox, inventoryPolicyReplica, now, newStockMovementID)
	inventoryRelease := command.NewReleaseOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryRequests, now, newStockMovementID)
	// An order sent back to quotation: its hold released once per request, the confirm's reserve voided when it has not run.
	inventoryReleaseReopened := command.NewReleaseReopenedOrderStockHandler(tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo,
		inventoryMovementRepo, inventoryOutbox, now, newStockMovementID)
	inventoryProducts := adapters.NewProductRepository(pool, tx)
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	inventoryDispatchStartedSub := subscribers.NewOrderDispatchStartedSubscriber(command.NewShipOrderForDispatchHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryPolicyReplica, inventoryOutbox, now, newStockMovementID))
	inventoryReceiptRecordedSub := subscribers.NewGoodsReceiptRecordedSubscriber(command.NewReceiveGoodsReceiptHandler(
		tx, inventoryRequests, inventoryProducts, inventoryBatchRepo, inventoryMovementRepo, inventoryPolicyReplica, inventoryOutbox, now, newBatchID, newStockMovementID))
	inventoryNoteRecordedSub := subscribers.NewDebitNoteRecordedSubscriber(command.NewReturnDebitNoteGoodsHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryPolicyReplica, inventoryOutbox, now, newStockMovementID))
	inventoryNoteCancelledSub := subscribers.NewDebitNoteCancelledSubscriber(command.NewRestoreMakerReturnHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, now, newStockMovementID))
	inventoryCancelRequestedSub := subscribers.NewGoodsReceiptCancelRequestedSubscriber(command.NewReverseGoodsReceiptHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryOutbox, now, newStockMovementID))
	inventorySalesReturnSub := subscribers.NewSalesReturnRequestedSubscriber(command.NewReceiveCustomerReturnHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryOutbox, now, newStockMovementID))
	inventoryReturnReversalSub := subscribers.NewSalesReturnReversalRequestedSubscriber(command.NewReverseCustomerReturnHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryOutbox, now, newStockMovementID))
	inventoryAbandonedSub := subscribers.NewStockRequestAbandonedSubscriber(command.NewAbandonStockRequestHandler(
		tx, inventoryRequests, inventoryOutbox, now))
	inventoryReversalAbandonedSub := subscribers.NewSalesReturnReversalAbandonedSubscriber(command.NewAbandonStockRequestHandler(
		tx, inventoryRequests, inventoryOutbox, now))
	inventoryReserveSub := subscribers.NewReserveStockSubscriber(inventoryReserve, logger)
	inventoryReleaseSub := subscribers.NewReleaseStockSubscriber(inventoryRelease, inventoryReleaseReopened, logger)
	// companysettings.policy_changed.v1 -> Inventory's replica of the company
	// commerce policy (ADR 0070): stored only when the version is newer.
	inventoryPolicyChangedSub := subscribers.NewPolicyChangedSubscriber(
		command.NewApplyPolicyHandler(tx, inventoryPolicyReplica), logger).WithExpiryRescan(rescan)

	// imports.held_rows_released.v1 -> the held catalogue rows a landed key released land in
	// Inventory's own transaction (design 2026-12-12 section 4.2.3).
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	importProducts := command.NewImportProductsHandler(tx, inventoryProducts, inventoryPolicyReplica, n.Suppliers, n.HeldRows,
		inventoryOutbox, now, newProductID, ids.NewV7)
	importBatches := command.NewImportBatchesHandler(tx, inventoryBatchRepo, inventoryProducts, inventoryMovementRepo,
		inventoryPolicyReplica, n.Suppliers, n.HeldRows, inventoryOutbox, now, newBatchID, newStockMovementID, ids.NewV7)
	inventoryHeldReleasedSub := subscribers.NewHeldRowsReleasedSubscriber(importProducts, importBatches, logger)

	// purchase.suppliers_imported.v1 -> the products that named a landed supplier as their maker are
	// linked to it (Inventory changes its own products; Purchase never calls Inventory).
	inventoryMakerRelinkSub := subscribers.NewMakerRelinkSubscriber(
		command.NewLinkMakersHandler(inventoryProducts, inventoryBatchRepo, n.Suppliers, now), logger)

	// Inventory's own events -> each product's stock facts, which the medicines list sorts and filters on.
	inventoryStockFactsSub := subscribers.NewStockFactsSubscriber(
		command.NewRecomputeStockFactsHandler(adapters.NewStockFacts(pool, tx)))

	return slices.Concat(subscribers.Handlers(inventoryReserveSub, inventoryReleaseSub, inventoryPolicyChangedSub, inventoryHeldReleasedSub, inventoryDispatchStartedSub, inventoryReceiptRecordedSub, inventoryNoteRecordedSub, inventoryNoteCancelledSub, inventoryCancelRequestedSub, inventorySalesReturnSub, inventoryReturnReversalSub, inventoryAbandonedSub, inventoryReversalAbandonedSub),
		subscribers.MakerRelinkHandlers(inventoryMakerRelinkSub),
		subscribers.StockFactsHandlers(inventoryStockFactsSub))
}
