// wire_orders.go — the worker side of the Orders module: the saga subscribers (ADR 0063 §4, BRD
// §6.4), its replica of the company commerce policy (ADR 0070) and the receivable scan.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersjobs "github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// wireOrders wires Orders' saga subscribers and its receivable scan. The order is dispatched by
// Dispatch's own transaction (ADR 0072), not by these handlers:
//
//	orders.order_packed.v1            → auto-invoice (packed → invoiced)
//	dispatch.consignment_note_created → attach (links the note; no state change)
//	dispatch.consignment_delivered    → attach + deliver (the order is already dispatched)
//	orders.order_cancelled.v1         → cancellation-note compensation
//	imports.held_rows_released.v1     → the released rows of Orders' import kinds, retried
func wireOrders(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	ordersOrderRepo := ordersadapters.NewOrderRepository(pool, tx)
	ordersInvoiceRepo := ordersadapters.NewInvoiceRepository(pool, tx)
	ordersCreditNoteRepo := ordersadapters.NewCreditNoteRepository(pool, tx)
	ordersAllocator := ordersadapters.NewInvoiceNumberAllocator(pool)
	newOrdersInvoiceID := func() invoice.ID { return invoice.ID(ids.NewV7().String()) }
	newOrdersCreditNoteID := func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }
	// The invoice is issued by an event that can arrive after a held batch's printed
	// month has ended, so it asks Inventory the same expiry question the pack asks.
	ordersStockGuard := bridges.HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(
		inventoryadapters.NewStockMovementRepository(pool, tx),
		inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), time.Now))}
	// It also asks what invoicing needs of the parties (Identity's company, CRM's lead) and of the held
	// batches (an MRP): an imported record may miss a field (completeness).
	ordersInvoiceOrder := orderscommand.NewInvoiceOrderHandler(tx, ordersOrderRepo, ordersInvoiceRepo, ordersAllocator, orderscommand.InvoiceOrderDeps{
		Stock: ordersStockGuard, MRP: bridges.HeldStockMRP{Held: inventoryquery.NewOrderHoldMRPHandler(inventoryadapters.NewStockMovementRepository(pool, tx))},
		Parties: bridges.SupplyStates{Tenants: adapters.NewTenantRepository(pool, tx), Tx: tx}, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx),
	}, time.Now, newOrdersInvoiceID)
	ordersAttach := orderscommand.NewAttachConsignmentHandler(ordersOrderRepo)
	ordersDeliver := orderscommand.NewMarkOrderDeliveredHandler(ordersOrderRepo, time.Now)
	ordersMint := orderscommand.NewMintCreditNoteHandler(tx, ordersCreditNoteRepo, ordersInvoiceRepo, ordersOrderRepo, ordersAllocator, time.Now, newOrdersCreditNoteID)
	ordersCompensate := orderscommand.NewCompensateOrderCancellationHandler(ordersInvoiceRepo, ordersCreditNoteRepo, ordersMint)
	ordersAutoInvoiceSub := orderssubscribers.NewAutoInvoiceSubscriber(ordersInvoiceOrder, logger)
	ordersConsignmentCreatedSub := orderssubscribers.NewConsignmentCreatedSubscriber(ordersAttach, logger)
	ordersConsignmentDeliveredSub := orderssubscribers.NewConsignmentDeliveredSubscriber(ordersAttach, ordersDeliver, logger)
	ordersCancelCompensationSub := orderssubscribers.NewCancelCompensationSubscriber(ordersCompensate, logger)
	// companysettings.policy_changed.v1 -> Orders' replica of the company commerce
	// policy (ADR 0070): stored only when the version is newer, so replay is harmless.
	ordersPolicyReplica := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	ordersPolicyChangedSub := orderssubscribers.NewPolicyChangedSubscriber(
		orderscommand.NewApplyPolicyHandler(tx, ordersPolicyReplica), logger)

	// imports.held_rows_released.v1 -> the held rows of Orders' import kinds, retried (the cascade). The
	// readers it needs from CRM and the Import inbox are bound by the composition root (Task X1).
	ordersAccounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	ordersImportAccounts := orderscommand.NewImportCustomerAccountsHandler(tx, bridges.UnboundCustomerKeys{}, ordersAccounts,
		bridges.UnboundHeldRows{}, ordersadapters.NewOutboxEnqueuer(), time.Now, ids.NewV7)
	ordersImportReceivables := orderscommand.NewImportOpeningReceivablesHandler(tx, ordersadapters.NewOpeningReceivableRepository(pool, tx),
		ordersAccounts, ordersPolicyReplica, bridges.UnboundHeldRows{}, ordersadapters.NewOutboxEnqueuer(), time.Now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	ordersHeldRowsReleasedSub := orderssubscribers.NewHeldRowsReleasedSubscriber(&ordersImportAccounts, &ordersImportReceivables, logger)

	// Orders: the receivable scan raises the due-soon and overdue alerts (design invoice-due-dates).
	if err := river.AddWorkerSafely(workers, ordersjobs.NewReceivableScanWorker(ordersadapters.NewReceivableScanRepository(pool, tx), ordersPolicyReplica, logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register orders receivable scan worker: %w", err)
	}
	return moduleWiring{
		handlers:  orderssubscribers.Handlers(ordersAutoInvoiceSub, ordersConsignmentCreatedSub, ordersConsignmentDeliveredSub, ordersCancelCompensationSub, ordersPolicyChangedSub, ordersHeldRowsReleasedSub),
		periodics: []*river.PeriodicJob{ordersjobs.ReceivableScanPeriodicJob()},
	}, nil
}
