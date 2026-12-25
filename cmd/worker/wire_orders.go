// wire_orders.go — the worker side of the Orders module: its saga subscribers (built by the module's
// service package) and the receivable scan.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersjobs "github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	ordersservice "github.com/leadkart/leadkart-go/internal/orders/service"
)

// wireOrders wires Orders' saga subscribers and its receivable scan.
func wireOrders(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	platform := ordersservice.Platform{Pool: pool, Tx: tx, Now: time.Now, Log: logger}
	handlers := ordersservice.NewSubscribers(platform,
		bridges.NewOrdersNeighbours(tx, time.Now, host.NewProductionHierarchyReader(tx), deps.HeldRows))

	// Orders: the receivable scan raises the due-soon and overdue alerts (design invoice-due-dates).
	if err := river.AddWorkerSafely(workers, ordersjobs.NewReceivableScanWorker(ordersadapters.NewReceivableScanRepository(pool, tx),
		ordersadapters.NewPolicyReplicaRepository(pool, tx), logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register orders receivable scan worker: %w", err)
	}
	return moduleWiring{
		handlers:  handlers,
		stalls:    ordersadapters.NewReceivableScanRepository(pool, tx).StallCounters(),
		periodics: []*river.PeriodicJob{ordersjobs.ReceivableScanPeriodicJob()},
	}, nil
}
