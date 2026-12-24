// wire_purchase.go — the worker side of the Purchase module: its replica of the company commerce
// policy, the held rows of its import kinds released by the Import inbox, and the daily due scan.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasejobs "github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
	purchaseservice "github.com/leadkart/leadkart-go/internal/purchase/service"
)

// wirePurchase wires Purchase's event subscribers ([purchaseservice.NewSubscribers]), its daily scan of
// orders past their expected date and bills coming due, and its saga stall counts.
func wirePurchase(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	handlers := purchaseservice.NewSubscribers(pool, tx, func() time.Time { return time.Now().UTC() }, deps.HeldRows, logger)
	// Purchase daily scan: orders past their expected date, bills coming due (one alert a day each).
	if err := river.AddWorkerSafely(workers, purchasejobs.NewDueScanWorker(purchaseadapters.NewDueScanRepository(pool, tx), logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register purchase due scan worker: %w", err)
	}
	stall := purchaseadapters.NewSagaStallPG(pool, tx)
	return moduleWiring{
		handlers:  handlers,
		periodics: []*river.PeriodicJob{purchasejobs.DuePeriodicJob()},
		// Purchase's two sagas (design X4E §3, §4): a receipt or a goods-return note pending past the stall bound.
		stalls: map[string]messaging.StallCounter{
			"purchase.goods_receipt": stall.CountStalledGoodsReceipts,
			"purchase.debit_note":    stall.CountStalledDebitNotes,
		},
	}, nil
}
