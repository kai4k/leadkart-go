// wire_dispatch.go — the worker side of the Dispatch module (ADR 0063, BRD §6.6, design X4E §2).
package main

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
)

// wireDispatch wires Dispatch's subscribers. Consumes the Orders `orders.order_packed.v1` event → mint
// a pending ConsignmentNote slot; `orders.order_cancelled.v1` → fail the consignment (compensation);
// and, as the initiator of the dispatch saga, `orders.order_dispatched.v1` / `orders.order_dispatch_refused.v1`
// → the note ends dispatched or dispatch_failed.
func wireDispatch(deps hostDeps) moduleWiring {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	dispatchRepo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	newConsignmentNoteID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	dispatchCreate := dispatchcommand.NewCreateConsignmentNoteHandler(tx, dispatchRepo, time.Now, newConsignmentNoteID)
	dispatchOrderPacked := dispatchsubscribers.NewOrderPackedIngestor(dispatchCreate)
	dispatchOrderCancelled := dispatchsubscribers.NewOrderCancelledSubscriber(
		dispatchquery.NewGetConsignmentNoteByOrderHandler(dispatchRepo),
		dispatchcommand.NewCancelForOrderHandler(dispatchRepo, time.Now),
		logger,
	)
	dispatchOutcome := dispatchsubscribers.NewDispatchOutcomeSubscriber(
		dispatchcommand.NewCompleteDispatchHandler(dispatchRepo, time.Now),
		dispatchcommand.NewFailDispatchHandler(dispatchRepo, time.Now),
	)
	return moduleWiring{
		handlers: append(
			dispatchsubscribers.Handlers(dispatchOrderPacked, dispatchOrderCancelled),
			dispatchsubscribers.DispatchOutcomeHandlers(dispatchOutcome)...),
		// The dispatch saga (design X4E §2): a note dispatching past the stall bound.
		stalls: map[string]messaging.StallCounter{
			"dispatch.consignment_note": dispatchadapters.NewSagaStallPG(pool, tx).CountStalledDispatches,
		},
	}
}
