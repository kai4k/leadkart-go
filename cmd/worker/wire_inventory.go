// wire_inventory.go — the worker side of the Inventory module: the true-hold reservation subscribers
// (ADR 0063 §4, BRD §6.5), its replica of the company commerce policy (ADR 0070) and the expiry and
// reorder scans.
package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryjobs "github.com/leadkart/leadkart-go/internal/inventory/app/jobs"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// wireInventory wires Inventory's subscribers and scans. Cross-module consumers of the Orders lifecycle
// keep stock holds honest (oversell prevention):
//
//	orders.order_confirmed.v1 → reserve FEFO stock (guard: available)
//	orders.order_cancelled.v1 → release the hold if still held
//	orders.order_reopened.v1  → release the hold once per request, void a reserve not yet run, answer orders
//
// and the three saga requests, each answered by event: orders.order_dispatch_started.v1 ships the hold,
// purchase.goods_receipt_recorded.v1 takes the receipt's stock in, purchase.debit_note_recorded.v1 returns the
// note's units to the maker.
//
// The hold is shipped (release + outbound) by Inventory's saga step when Orders starts the dispatch, not by
// the pack (ADR 0086); the pack no longer touches stock. The StockMovementRepository doubles as the
// ReservationLedger (the outstanding-by-batch reads driving release). The rescan enqueuer it returns
// is given the river client once the host has built it.
func wireInventory(deps hostDeps, workers *river.Workers) (moduleWiring, *riverRescanEnqueuer, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	inventoryBatchRepo := inventoryadapters.NewBatchRepository(pool, tx)
	inventoryMovementRepo := inventoryadapters.NewStockMovementRepository(pool, tx)
	inventoryOutbox := inventoryadapters.NewOutboxEnqueuer()
	newStockMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	// The company expiry rule is read from the Inventory replica of the policy.
	inventoryPolicyReplica := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	// The saga requests (design X4E): Orders and Purchase ask by event, each request is decided once in
	// inventory.stock_requests together with its effect and its reply, in one tenant transaction. An order's reserve
	// is decided there too, by the confirm's reservation request (apply credit plan 2 T8).
	inventoryRequests := inventoryadapters.NewStockRequestRepository(pool, tx)
	inventoryReserve := inventorycommand.NewReserveOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryRequests, inventoryOutbox, inventoryPolicyReplica, time.Now, newStockMovementID)
	inventoryRelease := inventorycommand.NewReleaseOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, time.Now, newStockMovementID)
	// An order sent back to quotation: its hold released once per request, the confirm's reserve voided when it has not run.
	inventoryReleaseReopened := inventorycommand.NewReleaseReopenedOrderStockHandler(tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo,
		inventoryMovementRepo, inventoryOutbox, time.Now, newStockMovementID)
	inventoryProducts := inventoryadapters.NewProductRepository(pool, tx)
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	inventoryDispatchStartedSub := inventorysubscribers.NewOrderDispatchStartedSubscriber(inventorycommand.NewShipOrderForDispatchHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryPolicyReplica, inventoryOutbox, time.Now, newStockMovementID))
	inventoryReceiptRecordedSub := inventorysubscribers.NewGoodsReceiptRecordedSubscriber(inventorycommand.NewReceiveGoodsReceiptHandler(
		tx, inventoryRequests, inventoryProducts, inventoryBatchRepo, inventoryMovementRepo, inventoryPolicyReplica, inventoryOutbox, time.Now, newBatchID, newStockMovementID))
	inventoryNoteRecordedSub := inventorysubscribers.NewDebitNoteRecordedSubscriber(inventorycommand.NewReturnDebitNoteGoodsHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryPolicyReplica, inventoryOutbox, time.Now, newStockMovementID))
	inventoryCancelRequestedSub := inventorysubscribers.NewGoodsReceiptCancelRequestedSubscriber(inventorycommand.NewReverseGoodsReceiptHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, inventoryOutbox, time.Now, newStockMovementID))
	inventorySalesReturnSub := inventorysubscribers.NewSalesReturnRequestedSubscriber(inventorycommand.NewReceiveCustomerReturnHandler(
		tx, inventoryRequests, inventoryBatchRepo, inventoryMovementRepo, time.Now, newStockMovementID))
	inventoryReserveSub := inventorysubscribers.NewReserveStockSubscriber(inventoryReserve, logger)
	inventoryReleaseSub := inventorysubscribers.NewReleaseStockSubscriber(inventoryRelease, inventoryReleaseReopened, logger)
	// companysettings.policy_changed.v1 -> Inventory's replica of the company
	// commerce policy (ADR 0070): stored only when the version is newer.
	inventoryRescanEnqueuer := inventoryadapters.NewExpiryRescanEnqueuer()
	inventoryAlertScanner := inventoryjobs.NewScanner(inventoryadapters.NewAlertScanRepository(pool, tx), inventoryPolicyReplica, logger, time.Now)
	inventoryPolicyChangedSub := inventorysubscribers.NewPolicyChangedSubscriber(
		inventorycommand.NewApplyPolicyHandler(tx, inventoryPolicyReplica), logger).WithExpiryRescan(inventoryRescanEnqueuer)

	// imports.held_rows_released.v1 -> the held catalogue rows a landed key released land in
	// Inventory's own transaction (design 2026-12-12 section 4.2.3).
	inventoryHeldReleasedSub := wireInventoryImports(deps, inventoryPolicyReplica)

	// purchase.suppliers_imported.v1 -> the products that named a landed supplier as their maker are
	// linked to it (Inventory changes its own products; Purchase never calls Inventory).
	inventoryMakerRelinkSub := inventorysubscribers.NewMakerRelinkSubscriber(
		inventorycommand.NewLinkMakersHandler(inventoryadapters.NewProductRepository(pool, tx), inventoryadapters.NewBatchRepository(pool, tx),
			bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx))}, deps.Now), logger)

	// Inventory's own events -> each product's stock facts, which the medicines list sorts and filters on.
	inventoryStockFactsSub := inventorysubscribers.NewStockFactsSubscriber(
		inventorycommand.NewRecomputeStockFactsHandler(inventoryadapters.NewStockFacts(pool, tx)))

	// Inventory expiry + reorder daily scans (BRD §6.5) — emit alert events
	// for batches nearing expiry / products below reorder level.
	inventoryAlertScan := inventoryadapters.NewAlertScanRepository(pool, tx)
	if err := river.AddWorkerSafely(workers, inventoryjobs.NewExpiryScanWorker(inventoryAlertScan, inventoryPolicyReplica, logger, time.Now)); err != nil {
		return moduleWiring{}, nil, fmt.Errorf("register inventory expiry scan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, inventoryjobs.NewExpiryRescanWorker(inventoryAlertScanner)); err != nil {
		return moduleWiring{}, nil, fmt.Errorf("register inventory expiry rescan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, inventoryjobs.NewReorderScanWorker(inventoryAlertScan, inventoryPolicyReplica, logger, time.Now)); err != nil {
		return moduleWiring{}, nil, fmt.Errorf("register inventory reorder scan worker: %w", err)
	}
	return moduleWiring{
		handlers: slices.Concat(inventorysubscribers.Handlers(inventoryReserveSub, inventoryReleaseSub, inventoryPolicyChangedSub, inventoryHeldReleasedSub, inventoryDispatchStartedSub, inventoryReceiptRecordedSub, inventoryNoteRecordedSub, inventoryCancelRequestedSub, inventorySalesReturnSub),
			inventorysubscribers.MakerRelinkHandlers(inventoryMakerRelinkSub),
			inventorysubscribers.StockFactsHandlers(inventoryStockFactsSub)),
		// 00:30 at the market default offset, and at worker start; the ledger makes a re-run a no-op.
		periodics: []*river.PeriodicJob{inventoryjobs.ExpiryPeriodicJob(), inventoryjobs.ReorderPeriodicJob()},
	}, inventoryRescanEnqueuer, nil
}

// wireInventoryImports builds the products and batches imports the cascade's retries land through. The
// handlers are the ones the HTTP retry uses, so they take the held-row read too. A maker key resolves to
// the supplier Purchase landed under it.
func wireInventoryImports(deps hostDeps, policy *inventoryadapters.PolicyReplicaRepository) *inventorysubscribers.HeldRowsReleasedSubscriber {
	pool, tx := deps.Pool, deps.Tx
	suppliers := bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx))}
	products := inventoryadapters.NewProductRepository(pool, tx)
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	importProducts := inventorycommand.NewImportProductsHandler(tx, products, policy, suppliers, deps.HeldRows,
		inventoryadapters.NewOutboxEnqueuer(), deps.Now, newProductID, ids.NewV7)
	importBatches := inventorycommand.NewImportBatchesHandler(tx, inventoryadapters.NewBatchRepository(pool, tx), products,
		inventoryadapters.NewStockMovementRepository(pool, tx), policy, suppliers, deps.HeldRows,
		inventoryadapters.NewOutboxEnqueuer(), deps.Now, newBatchID, newMovementID, ids.NewV7)
	return inventorysubscribers.NewHeldRowsReleasedSubscriber(importProducts, importBatches, deps.Log)
}

// riverRescanEnqueuer is the host's name for Inventory's own enqueuer (the type lives in the module's
// adapters); main binds the River client into it once the client is built.
type riverRescanEnqueuer = inventoryadapters.ExpiryRescanEnqueuer
