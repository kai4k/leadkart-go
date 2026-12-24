// wire_purchase.go — the worker side of the Purchase module: its replica of the company commerce
// policy, the held rows of its import kinds released by the Import inbox, and the daily due scan.
package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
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
	// section 4.2.3). The inbox's held rows are read through the imports query.
	suppliers, payables := purchaseadapters.NewSupplierRepository(pool, tx), purchaseadapters.NewOpeningPayableRepository(pool, tx)
	now := func() time.Time { return time.Now().UTC() }
	supplierImport := purchasecommand.NewImportSuppliersHandler(tx, suppliers, deps.HeldRows, purchaseadapters.NewOutboxEnqueuer(), now,
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, ids.NewV7)
	payableImport := purchasecommand.NewImportOpeningPayablesHandler(tx, payables, suppliers, deps.HeldRows, purchaseadapters.NewOutboxEnqueuer(), now,
		func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }, ids.NewV7)
	heldRowsReleasedSub := purchasesubscribers.NewHeldRowsReleasedSubscriber(supplierImport, payableImport, logger)
	// inventory.purchased_stock_received.v1 / purchased_stock_refused.v1 / stock_returned_to_maker.v1 / stock_return_refused.v1 -> the
	// pending goods receipt or debit note settled (design X4E §3, §4). A material accepted while active completes at
	// confirm, so every answer of the closed list can be applied.
	receipts, orders, materials, bills, notes := purchaseadapters.NewGoodsReceiptRepository(pool, tx), purchaseadapters.NewPurchaseOrderRepository(pool, tx),
		purchaseadapters.NewMaterialRepository(pool, tx), purchaseadapters.NewBillRepository(pool, tx), purchaseadapters.NewDebitNoteRepository(pool, tx)
	money := purchaseadapters.NewSupplierMoneyLock(pool) // an answer that moves a supplier's money takes it first
	newLedgerID := func() string { return ids.NewV7().String() }
	stockOutcomesSub := purchasesubscribers.NewStockOutcomesSubscriber(
		purchasecommand.NewConfirmReceiptHandler(tx, purchaseadapters.NewMaterialLock(pool), receipts, materials, now, newLedgerID),
		purchasecommand.NewFailReceiptHandler(tx, receipts, orders, now),
		purchasecommand.NewIssueDebitNoteOnReturnHandler(tx, money, notes, now),
		purchasecommand.NewFailDebitNoteHandler(tx, money, notes, bills, now))
	// purchase.goods_receipt_cancel_started.v1 and Inventory's answers -> the cancelling goods receipt (design X4E).
	receiptCancelSub := purchasesubscribers.NewReceiptCancelSubscriber(purchasecommand.ReceiptCancelDeps{UoW: tx, Lock: purchaseadapters.NewMaterialLock(pool),
		Receipts: receipts, Orders: orders, Materials: materials, Now: now, NewID: newLedgerID})
	// purchase.bill_cancelled.v1 -> the receipts it billed take the quantities back (plan W1 Task 4).
	billCancelledSub := purchasesubscribers.NewBillCancelledSubscriber(purchasecommand.NewReleaseReceiptBillingHandler(receipts, now))
	// Purchase daily scan: orders past their expected date, bills coming due (one alert a day each).
	if err := river.AddWorkerSafely(workers, purchasejobs.NewDueScanWorker(purchaseadapters.NewDueScanRepository(pool, tx), logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register purchase due scan worker: %w", err)
	}
	stall := purchaseadapters.NewSagaStallPG(pool, tx)
	return moduleWiring{
		handlers: slices.Concat(purchasesubscribers.Handlers(purchasePolicyChangedSub), purchasesubscribers.HeldRowsReleasedHandlers(heldRowsReleasedSub),
			purchasesubscribers.StockOutcomeHandlers(stockOutcomesSub), purchasesubscribers.BillCancelledHandlers(billCancelledSub),
			purchasesubscribers.ReceiptCancelHandlers(receiptCancelSub)),
		periodics: []*river.PeriodicJob{purchasejobs.DuePeriodicJob()},
		// Purchase's two sagas (design X4E §3, §4): a receipt or a goods-return note pending past the stall bound.
		stalls: map[string]messaging.StallCounter{
			"purchase.goods_receipt": stall.CountStalledGoodsReceipts,
			"purchase.debit_note":    stall.CountStalledDebitNotes,
		},
	}, nil
}
