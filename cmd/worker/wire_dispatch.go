// wire_dispatch.go — the worker side of the Dispatch module (ADR 0063, BRD §6.6, design X4E §2).
package main

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
)

// wireDispatch wires Dispatch's subscribers. Consumes the Orders `orders.order_packed.v1` event → mint
// a pending ConsignmentNote slot (or refresh it for a newer pack); `orders.order_cancelled.v1` → fail the
// consignment (compensation); `orders.order_reopened.v1` → withdraw a packed order's note (apply credit plan 2
// T8); and, as the initiator of the dispatch saga, `orders.order_dispatched.v1` / `orders.order_dispatch_refused.v1`
// → the note ends dispatched or dispatch_failed.
func wireDispatch(deps hostDeps) moduleWiring {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	dispatchRepo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	// the latest reopen of each order, read and written under the order's note lock its writers take first
	dispatchReopens, dispatchLock := dispatchadapters.NewOrderReopenRepository(pool), dispatchadapters.NewOrderNotesLocker(pool)
	// the orders cancelled before their note existed (a late create of that note lands failed)
	dispatchCancellations := dispatchadapters.NewOrderCancellationRepository(pool)
	newConsignmentNoteID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	dispatchCreate := dispatchcommand.NewCreateConsignmentNoteHandler(tx, dispatchRepo, dispatchLock, dispatchReopens, dispatchCancellations, time.Now, newConsignmentNoteID)
	dispatchOrderPacked := dispatchsubscribers.NewOrderPackedIngestor(dispatchCreate)
	dispatchOrderCancelled := dispatchsubscribers.NewOrderCancelledSubscriber(
		dispatchcommand.NewCancelForOrderHandler(tx, dispatchRepo, dispatchLock, dispatchCancellations, time.Now),
		logger,
	)
	dispatchOutcome := dispatchsubscribers.NewDispatchOutcomeSubscriber(
		dispatchcommand.NewCompleteDispatchHandler(dispatchRepo, time.Now),
		dispatchcommand.NewFailDispatchHandler(tx, dispatchRepo, dispatchLock, dispatchReopens, time.Now),
	)
	dispatchOrderReopened := dispatchsubscribers.NewOrderReopenedSubscriber(
		dispatchcommand.NewWithdrawForReopenHandler(tx, dispatchRepo, dispatchLock, dispatchReopens))
	// the value of each order's invoice, which the e-way rule reads
	dispatchInvoiceIssued := dispatchsubscribers.NewInvoiceIssuedSubscriber(
		dispatchcommand.NewRecordInvoiceValueHandler(tx, dispatchLock, dispatchadapters.NewOrderInvoiceRepository(pool)))
	handlers := dispatchsubscribers.Handlers(dispatchOrderPacked, dispatchOrderCancelled)
	handlers = append(handlers, dispatchsubscribers.DispatchOutcomeHandlers(dispatchOutcome)...)
	handlers = append(handlers, dispatchsubscribers.OrderReopenedHandlers(dispatchOrderReopened)...)
	handlers = append(handlers, dispatchsubscribers.InvoiceIssuedHandlers(dispatchInvoiceIssued)...)
	return moduleWiring{
		handlers: handlers,
		// The dispatch saga (design X4E §2): a note dispatching past the stall bound.
		stalls: map[string]messaging.StallCounter{
			"dispatch.consignment_note": dispatchadapters.NewSagaStallPG(pool, tx).CountStalledDispatches,
		},
	}
}
