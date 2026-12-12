// wire_dispatch.go — the worker side of the Dispatch module (ADR 0063, BRD §6.6).
package main

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
)

// wireDispatch wires Dispatch's subscribers. Consumes the Orders `orders.order_packed.v1` event → mint
// a pending ConsignmentNote slot; `orders.order_cancelled.v1` → fail the consignment (compensation).
func wireDispatch(deps hostDeps) moduleWiring {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	dispatchRepo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	newConsignmentNoteID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	dispatchCreate := dispatchcommand.NewCreateConsignmentNoteHandler(tx, dispatchRepo, time.Now, newConsignmentNoteID)
	dispatchOrderPacked := dispatchsubscribers.NewOrderPackedIngestor(dispatchCreate, logger)
	dispatchOrderCancelled := dispatchsubscribers.NewOrderCancelledSubscriber(
		dispatchquery.NewGetConsignmentNoteByOrderHandler(dispatchRepo),
		dispatchcommand.NewMarkFailedHandler(dispatchRepo, time.Now),
		logger,
	)
	return moduleWiring{handlers: dispatchsubscribers.Handlers(dispatchOrderPacked, dispatchOrderCancelled)}
}
