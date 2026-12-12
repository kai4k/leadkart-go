// wire_purchase.go — the worker side of the Purchase module: its replica of the company commerce
// policy and the daily due scan.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasejobs "github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// wirePurchase wires companysettings.policy_changed.v1 -> Purchase's own replica of the company
// commerce policy (its receipt and bill tolerances; ADR 0070 D6, addendum G4): stored only when the
// version is newer; and the daily scan of orders past their expected date and bills coming due.
func wirePurchase(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	purchasePolicyChangedSub := purchasesubscribers.NewPolicyChangedSubscriber(
		purchasecommand.NewApplyPolicyHandler(tx, purchaseadapters.NewPolicyReplicaRepository(pool, tx)), logger)
	// Purchase daily scan: orders past their expected date, bills coming due (one alert a day each).
	if err := river.AddWorkerSafely(workers, purchasejobs.NewDueScanWorker(purchaseadapters.NewDueScanRepository(pool, tx), logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register purchase due scan worker: %w", err)
	}
	return moduleWiring{
		handlers:  purchasesubscribers.Handlers(purchasePolicyChangedSub),
		periodics: []*river.PeriodicJob{purchasejobs.DuePeriodicJob()},
	}, nil
}
