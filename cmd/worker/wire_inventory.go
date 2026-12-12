// wire_inventory.go — the worker side of the Inventory module: the true-hold reservation subscribers
// (ADR 0063 §4, BRD §6.5), its replica of the company commerce policy (ADR 0070) and the expiry and
// reorder scans.
package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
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
//
// The hold is shipped (release + outbound) by Dispatch's own transaction when the goods leave, not by
// an event (ADR 0072); the pack no longer touches stock. The StockMovementRepository doubles as the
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
	inventoryReserve := inventorycommand.NewReserveOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryOutbox, inventoryPolicyReplica, time.Now, newStockMovementID)
	inventoryRelease := inventorycommand.NewReleaseOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, time.Now, newStockMovementID)
	inventoryReserveSub := inventorysubscribers.NewReserveStockSubscriber(inventoryReserve, logger)
	inventoryReleaseSub := inventorysubscribers.NewReleaseStockSubscriber(inventoryRelease, logger)
	// companysettings.policy_changed.v1 -> Inventory's replica of the company
	// commerce policy (ADR 0070): stored only when the version is newer.
	inventoryRescanEnqueuer := &riverRescanEnqueuer{}
	inventoryAlertScanner := inventoryjobs.NewScanner(inventoryadapters.NewAlertScanRepository(pool, tx), inventoryPolicyReplica, logger, time.Now)
	inventoryPolicyChangedSub := inventorysubscribers.NewPolicyChangedSubscriber(
		inventorycommand.NewApplyPolicyHandler(tx, inventoryPolicyReplica), logger).WithExpiryRescan(inventoryRescanEnqueuer)

	// imports.held_rows_released.v1 -> the held catalogue rows a landed key released land in
	// Inventory's own transaction (design 2026-12-12 section 4.2.3).
	inventoryHeldReleasedSub := wireInventoryImports(deps, inventoryPolicyReplica)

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
		handlers: inventorysubscribers.Handlers(inventoryReserveSub, inventoryReleaseSub, inventoryPolicyChangedSub, inventoryHeldReleasedSub),
		// 00:30 at the market default offset, and at worker start; the ledger makes a re-run a no-op.
		periodics: []*river.PeriodicJob{inventoryjobs.ExpiryPeriodicJob(), inventoryjobs.ReorderPeriodicJob()},
	}, inventoryRescanEnqueuer, nil
}

// wireInventoryImports builds the products and batches imports the cascade's retries land through. The
// released rows carry their payloads, but the handlers are the ones the HTTP retry uses, so they take the
// inbox read too. A maker key resolves to the supplier the import landed under it, through the imports
// ledger (interim, until Purchase answers keys).
func wireInventoryImports(deps hostDeps, policy *inventoryadapters.PolicyReplicaRepository) *inventorysubscribers.HeldRowsReleasedSubscriber {
	pool, tx := deps.Pool, deps.Tx
	keys := bridges.ImportLedger{Keys: importsquery.NewKnownKeysHandler(importsadapters.NewSourceKeyLedger(pool, tx))}
	held := bridges.HeldRows{Rows: importsquery.NewGetInboxRowHandler(importsadapters.NewInboxRepository(pool, tx)), NotFound: inventorycommand.ErrInboxRowNotFound}
	suppliers := bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx)), Keys: keys}
	products := inventoryadapters.NewProductRepository(pool, tx)
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	importProducts := inventorycommand.NewImportProductsHandler(tx, products, policy, suppliers, held,
		inventoryadapters.NewOutboxEnqueuer(), deps.Now, newProductID, ids.NewV7)
	importBatches := inventorycommand.NewImportBatchesHandler(tx, inventoryadapters.NewBatchRepository(pool, tx), products,
		inventoryadapters.NewStockMovementRepository(pool, tx), policy, suppliers, held,
		inventoryadapters.NewOutboxEnqueuer(), deps.Now, newBatchID, newMovementID, ids.NewV7)
	return inventorysubscribers.NewHeldRowsReleasedSubscriber(importProducts, importBatches)
}

// riverRescanEnqueuer enqueues the per-tenant expiry rescan on the River client,
// which exists only after the subscribers are built (it is set before the router runs).
type riverRescanEnqueuer struct {
	client *jobs.Client
}

func (e *riverRescanEnqueuer) EnqueueExpiryRescan(ctx context.Context, tenantID uuid.UUID) error {
	if e.client == nil {
		return errors.New("river client not ready")
	}
	if _, err := e.client.Insert(ctx, inventoryjobs.ExpiryRescanJob{TenantID: tenantID.String()}, nil); err != nil {
		return fmt.Errorf("insert expiry rescan job: %w", err)
	}
	return nil
}
