// wire_purchase.go — the worker side of the Purchase module: its replica of the company commerce
// policy, the held rows of its import kinds released by the Import inbox, and the daily due scan.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasejobs "github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// wirePurchase wires companysettings.policy_changed.v1 -> Purchase's own replica of the company
// commerce policy (its receipt and bill tolerances; ADR 0070 D6, addendum G4): stored only when the
// version is newer; and the daily scan of orders past their expected date and bills coming due.
func wirePurchase(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	purchasePolicyChangedSub := purchasesubscribers.NewPolicyChangedSubscriber(
		purchasecommand.NewApplyPolicyHandler(tx, purchaseadapters.NewPolicyReplicaRepository(pool, tx)), logger)
	// imports.held_rows_released.v1 -> the held rows of Purchase's kinds, retried (the cascade, design 2026-12-12
	// section 4.2.3). The inbox's held rows are read through the imports query once Task X1 binds it.
	suppliers, payables := purchaseadapters.NewSupplierRepository(pool, tx), purchaseadapters.NewOpeningPayableRepository(pool, tx)
	now := func() time.Time { return time.Now().UTC() }
	supplierImport := purchasecommand.NewImportSuppliersHandler(tx, suppliers, bridges.UnboundHeldRows{}, purchaseadapters.NewOutboxEnqueuer(), now,
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, ids.NewV7)
	payableImport := purchasecommand.NewImportOpeningPayableRowsHandler(tx, payables, suppliers, bridges.UnboundHeldRows{}, purchaseadapters.NewOutboxEnqueuer(), now,
		func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }, ids.NewV7)
	heldRowsReleasedSub := purchasesubscribers.NewHeldRowsReleasedSubscriber(supplierImport, payableImport, logger)
	// Purchase daily scan: orders past their expected date, bills coming due (one alert a day each).
	if err := river.AddWorkerSafely(workers, purchasejobs.NewDueScanWorker(purchaseadapters.NewDueScanRepository(pool, tx), logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register purchase due scan worker: %w", err)
	}
	return moduleWiring{
		handlers:  append(purchasesubscribers.Handlers(purchasePolicyChangedSub), purchasesubscribers.HeldRowsReleasedHandlers(heldRowsReleasedSub)...),
		periodics: []*river.PeriodicJob{purchasejobs.DuePeriodicJob()},
	}, nil
}
