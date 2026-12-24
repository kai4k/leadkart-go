// wire_inventory.go — the worker side of the Inventory module: the true-hold reservation subscribers
// (ADR 0063 §4, BRD §6.5), its replica of the company commerce policy (ADR 0070) and the expiry and
// reorder scans.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryjobs "github.com/leadkart/leadkart-go/internal/inventory/app/jobs"
	inventoryservice "github.com/leadkart/leadkart-go/internal/inventory/service"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// wireInventory wires Inventory's event handlers (internal/inventory/service, with the real bridges) and
// its expiry and reorder scans. The rescan enqueuer it returns is given the river client once the host
// has built it.
func wireInventory(deps hostDeps, workers *river.Workers) (moduleWiring, *riverRescanEnqueuer, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	// The company expiry rule is read from the Inventory replica of the policy.
	inventoryPolicyReplica := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	inventoryRescanEnqueuer := inventoryadapters.NewExpiryRescanEnqueuer()
	inventoryAlertScanner := inventoryjobs.NewScanner(inventoryadapters.NewAlertScanRepository(pool, tx), inventoryPolicyReplica, logger, time.Now)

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
		handlers: inventoryservice.NewEventHandlers(pool, tx, inventoryservice.Neighbours{
			Members:   bridges.NewMemberNames(tx),
			Suppliers: bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx))},
			HeldRows:  deps.HeldRows,
		}, inventoryRescanEnqueuer, logger),
		// 00:30 at the market default offset, and at worker start; the ledger makes a re-run a no-op.
		periodics: []*river.PeriodicJob{inventoryjobs.ExpiryPeriodicJob(), inventoryjobs.ReorderPeriodicJob()},
	}, inventoryRescanEnqueuer, nil
}

// riverRescanEnqueuer is the host's name for Inventory's own enqueuer (the type lives in the module's
// adapters); main binds the River client into it once the client is built.
type riverRescanEnqueuer = inventoryadapters.ExpiryRescanEnqueuer
