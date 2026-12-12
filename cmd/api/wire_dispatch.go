// wire_dispatch.go — the composition root of the Dispatch module (ADR 0063, ADR 0072).

package main

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"

	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"

	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// wireDispatch wires the Dispatch module per ADR 0063 (BRD §6.6).
// Shares the pool + transactor; the create command runs under a UoW while
// the status transitions use the repository's own UpdateByID tx.
func wireDispatch(deps hostDeps) dispatchapp.Application {
	return wireDispatchWith(deps, dispatchWiringHooks{})
}

// dispatchWiringHooks is a seam for tests: each hook wraps one part of the dispatch
// transaction as the production constructor built it, so a proof can make a step fail after it
// did its work and still run the production wiring (never a hand-built copy of it). The zero
// value wraps nothing.
type dispatchWiringHooks struct {
	notes func(consignmentnote.Repository) consignmentnote.Repository
	order func(dispatchcommand.OrderShipper) dispatchcommand.OrderShipper
	stock func(dispatchcommand.StockShipper) dispatchcommand.StockShipper
	// shipBatches and shipLedger wrap the batch repository and the reservation ledger the
	// stock step is built from (a proof that must control the order locks are taken in).
	shipBatches func(batch.Repository) batch.Repository
	shipLedger  func(inventorycommand.ReservationLedger) inventorycommand.ReservationLedger
}

func wireDispatchWith(deps hostDeps, hooks dispatchWiringHooks) dispatchapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	repo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	// The dispatch moves stock, order and note in ONE transaction (ADR 0072). Orders and
	// Inventory each supply one step, bound here because modules never import each other;
	// every repository the steps call joins the transaction the handler opens.
	orderShipper := bridges.OrderShipper{Dispatch: orderscommand.NewDispatchOrderHandler(ordersadapters.NewOrderRepository(pool, tx), now)}
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	var shipBatches batch.Repository = inventoryadapters.NewBatchRepository(pool, tx)
	if hooks.shipBatches != nil {
		shipBatches = hooks.shipBatches(shipBatches)
	}
	var shipLedger inventorycommand.ReservationLedger = movements
	if hooks.shipLedger != nil {
		shipLedger = hooks.shipLedger(shipLedger)
	}
	stockShipper := bridges.StockShipper{Ship: inventorycommand.NewShipOrderStockHandler(
		shipBatches, movements, shipLedger,
		inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), now),
		now, func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) })}
	newID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	// a note names its order (Orders' number) and the order's customer (CRM's name), batched per read (RW2-2)
	noteNames := dispatchquery.WithNames(ordersadapters.NewOrderNumbers(pool, tx), crmadapters.NewLeadDirectory(pool, tx))

	var notes consignmentnote.Repository = repo
	if hooks.notes != nil {
		notes = hooks.notes(notes)
	}
	var orderStep dispatchcommand.OrderShipper = orderShipper
	if hooks.order != nil {
		orderStep = hooks.order(orderStep)
	}
	var stockStep dispatchcommand.StockShipper = stockShipper
	if hooks.stock != nil {
		stockStep = hooks.stock(stockStep)
	}
	// goods leave only for a customer with an address and a pincode (CRM, inside the dispatch tx)
	customerAddress := bridges.CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(crmadapters.NewLeadDirectory(pool, tx))}

	return dispatchapp.Application{
		// a consignment note follows its order's lead scope (ADR 0076 N-9)
		LeadTeam:        newProductionHierarchyReader(tx),
		LeadAssignments: newCrmLeadAssignments(pool, tx),
		OrderLeads:      orderLeadLookup{tx: tx},
		Commands: dispatchapp.Commands{
			CreateConsignmentNote: dispatchcommand.NewCreateConsignmentNoteHandler(tx, repo, now, newID),
			MarkDispatched:        dispatchcommand.NewMarkDispatchedHandler(tx, notes, orderStep, stockStep, customerAddress, now),
			MarkInTransit:         dispatchcommand.NewMarkInTransitHandler(repo, now),
			MarkDelivered:         dispatchcommand.NewMarkDeliveredHandler(repo, now),
			MarkFailed:            dispatchcommand.NewMarkFailedHandler(repo, now),
		},
		Queries: dispatchapp.Queries{
			GetConsignmentNote:        dispatchquery.NewGetConsignmentNoteHandler(repo, noteNames),
			GetConsignmentNoteByOrder: dispatchquery.NewGetConsignmentNoteByOrderHandler(repo, noteNames),
			ListConsignmentNotes: dispatchquery.NewListConsignmentNotesPageHandler(
				dispatchadapters.NewConsignmentNoteReader(pool, tx), newCrmLeadAssignments(pool, tx), noteNames),
		},
	}
}
