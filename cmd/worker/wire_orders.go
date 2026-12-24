// wire_orders.go — the worker side of the Orders module: the saga subscribers (ADR 0063 §4, BRD
// §6.4), its replica of the company commerce policy (ADR 0070) and the receivable scan.
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersjobs "github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// wireOrders wires Orders' saga subscribers and its receivable scan. The order is dispatched by
// the dispatch saga's own subscribers (ADR 0086), not by these handlers:
//
//	orders.order_packed.v1            → auto-invoice (packed → invoiced)
//	dispatch.consignment_note_created → attach (links the note; no state change)
//	dispatch.consignment_delivered    → attach + deliver (the order is already dispatched)
//	orders.order_cancelled.v1         → the cancel's settlement: cancellation note, earmarks released, money kept or refunded
//	imports.held_rows_released.v1     → the released rows of Orders' import kinds, retried
//	dispatch.consignment_dispatch_requested.v1 → the dispatch decision (locks the order, asks Inventory)
//	inventory.order_stock_shipped.v1  → the order dispatched
//	inventory.order_stock_ship_refused.v1 → the order back to invoiced
//	orders.order_paid_by_cheque.v1    → a waiting order takes the cleared cheque line as its token
//	orders.cheque_payment_returned.v1 → the order gives back the token that line paid
//	orders.invoice_issued.v1          → the invoice's receivable opens under the customer's money lock; the held token applies
//	orders.receipt_recorded.v2        → a receipt for an order reaches the order (accepted or refused)
//	orders.order_token_accepted.v1    → the receipt is held for the order (applied when its invoice owes)
//	orders.order_token_refused.v1     → the receipt is released with the reason
//	inventory.order_stock_released.v1 → an order sent back to quotation may be confirmed again
//	orders.receipt_cancelled.v1       → the order applies the choice its token receipt's cancel made (recorded)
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
		inventoryadapters.NewPolicyReplicaRepository(pool, tx), time.Now)}
	// It also asks what invoicing needs of the parties (Identity's company, CRM's lead) and of the held
	// batches (an MRP): an imported record may miss a field (completeness).
	ordersInvoiceOrder := orderscommand.NewInvoiceOrderHandler(tx, ordersOrderRepo, ordersInvoiceRepo, ordersAllocator, orderscommand.InvoiceOrderDeps{
		Stock: ordersStockGuard, HeldGaps: bridges.HeldStockInvoiceGap{Held: inventoryquery.NewOrderHoldInvoiceGapHandler(inventoryadapters.NewStockMovementRepository(pool, tx))},
		Parties: bridges.NewSupplyStates(tx), Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Events: ordersadapters.NewOutboxEnqueuer(),
		Blocks: bridges.NewInvoiceParties(tx), Batches: ordersadapters.NewBatchAllocations(pool, tx),
	}, time.Now, newOrdersInvoiceID)
	ordersAttach := orderscommand.NewAttachConsignmentHandler(ordersOrderRepo)
	ordersDeliver := orderscommand.NewMarkOrderDeliveredHandler(ordersOrderRepo, time.Now)
	ordersAccounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	// The dispatch saga (design X4E §2): Dispatch asks, Orders decides against its ledger and hands the
	// confirmed items to Inventory, and Inventory's answer settles the order.
	ordersDispatchRequests := ordersadapters.NewDispatchRequestRepository(pool, tx)
	ordersDispatchOutbox := ordersadapters.NewOutboxEnqueuer()
	ordersDispatchSagaSub := orderssubscribers.NewDispatchSagaSubscriber(
		orderscommand.NewStartDispatchHandler(tx, ordersOrderRepo, ordersDispatchRequests, ordersAccounts, ordersadapters.NewGateFacts(pool, tx), ordersDispatchOutbox, time.Now),
		orderscommand.NewConfirmDispatchHandler(tx, ordersOrderRepo, ordersDispatchRequests, ordersDispatchOutbox, time.Now),
		orderscommand.NewReverseDispatchHandler(tx, ordersOrderRepo, ordersDispatchRequests, ordersDispatchOutbox, time.Now))
	ordersAutoInvoiceSub := orderssubscribers.NewAutoInvoiceSubscriber(ordersInvoiceOrder)
	ordersConsignmentCreatedSub := orderssubscribers.NewConsignmentCreatedSubscriber(ordersAttach, logger)
	ordersConsignmentDeliveredSub := orderssubscribers.NewConsignmentDeliveredSubscriber(ordersAttach, ordersDeliver, logger)
	// companysettings.policy_changed.v1 -> Orders' replica of the company commerce
	// policy (ADR 0070): stored only when the version is newer, so replay is harmless.
	ordersPolicyReplica := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	ordersPolicyChangedSub := orderssubscribers.NewPolicyChangedSubscriber(
		orderscommand.NewApplyPolicyHandler(tx, ordersPolicyReplica))

	// imports.held_rows_released.v1 -> the held rows of Orders' import kinds, retried (the cascade). The
	// readers it needs from CRM and the Import inbox are bound by the composition root.
	ordersImportAccounts := orderscommand.NewImportCustomerAccountsHandler(tx, bridges.NewCustomerKeys(tx), ordersAccounts,
		deps.HeldRows, ordersadapters.NewOutboxEnqueuer(), time.Now, ids.NewV7)
	ordersImportReceivables := orderscommand.NewImportOpeningReceivablesHandler(tx, ordersadapters.NewOpeningReceivableRepository(pool, tx),
		ordersAccounts, ordersPolicyReplica, deps.HeldRows, ordersadapters.NewOutboxEnqueuer(), time.Now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	ordersHeldRowsReleasedSub := orderssubscribers.NewHeldRowsReleasedSubscriber(&ordersImportAccounts, &ordersImportReceivables, logger)

	// The cheque token (apply credit plan 2 T2): a money write never moves an order; the order takes a cleared cheque line
	// as its token, or gives it back, in its own transaction.
	ordersPayments := ordersadapters.NewPaymentRepository(pool, tx)
	ordersChequeTokenSub := orderssubscribers.NewChequeTokenSubscriber(
		orderscommand.NewTakeChequeTokenHandler(tx, ordersOrderRepo, ordersPayments, time.Now),
		orderscommand.NewReturnChequeTokenHandler(tx, ordersOrderRepo, ordersPayments, time.Now))

	// An issued invoice opens its receivable by event, in a money transaction under the customer's money lock (apply credit
	// plan 2 T3: the issue holds only its order's lock), and the order's held token is applied to it there (T7). The token
	// saga (T7): a receipt recorded for an order reaches the order, which takes it as its token or refuses it in its own
	// transaction; the money side holds or releases it in its own.
	ordersReceipts := ordersadapters.NewReceiptRepository(pool, tx)
	// The cancel's settlement (apply credit plan 2 T10): the money on a cancelled order is kept as an advance or refunded,
	// as the person chose on the cancel, under the customer's money lock, and the outcome recorded once.
	ordersCancelCompensationSub := orderssubscribers.NewCancelCompensationSubscriber(orderscommand.NewSettleOrderCancellationHandler(tx, ordersAccounts,
		orderscommand.SettleOrderCancellationDeps{
			Orders: ordersOrderRepo, Settlements: ordersadapters.NewCancelSettlementRepository(pool, tx), Receipts: ordersReceipts,
			Payments: ordersadapters.NewPaymentRepository(pool, tx), Refunds: ordersadapters.NewAdvanceRefundRepository(pool, tx),
			Numbers: ordersadapters.NewDocumentNumberAllocator(pool), OnOrder: ordersadapters.NewOrderMoney(pool, tx),
			Receivables: ordersadapters.NewReceivableStore(pool, tx), Terms: ordersPolicyReplica,
			Notes: orderscommand.MintCreditNoteDeps{Events: ordersadapters.NewOutboxEnqueuer(), CreditNotes: ordersCreditNoteRepo, Invoices: ordersInvoiceRepo, Allocator: ordersAllocator,
				Now: time.Now, NewCreditNoteID: newOrdersCreditNoteID},
			NewPaymentID: func() payment.ID { return payment.ID(ids.NewV7().String()) },
			NewReceiptID: func() receipt.ID { return receipt.ID(ids.NewV7().String()) },
			NewRefundID:  func() advancerefund.ID { return advancerefund.ID(ids.NewV7().String()) },
		}, time.Now))
	ordersTokens := orderscommand.TokenMoney{
		Receipts: ordersReceipts, Applications: ordersadapters.NewCreditApplicationRepository(pool, tx),
		Balances: ordersadapters.NewCreditBalances(pool, tx), Invoices: ordersInvoiceRepo, Terms: ordersPolicyReplica, Now: time.Now,
		NewApplicationID: func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) },
	}
	ordersInvoiceReceivableSub := orderssubscribers.NewInvoiceReceivableSubscriber(
		orderscommand.NewOpenInvoiceReceivableHandler(tx, ordersAccounts, ordersadapters.NewReceivableStore(pool, tx), ordersTokens))
	ordersTokenSagaSub := orderssubscribers.NewTokenSagaSubscriber(
		orderscommand.NewAcceptTokenReceiptHandler(tx, ordersOrderRepo, ordersReceipts, ordersadapters.NewTokenAnswerRepository(pool, tx),
			ordersadapters.NewOutboxEnqueuer(), time.Now),
		orderscommand.NewHoldEarmarkHandler(tx, ordersAccounts, ordersTokens),
		orderscommand.NewReleaseEarmarkHandler(tx, ordersAccounts, ordersOrderRepo, ordersReceipts, time.Now))

	// Orders: the receivable scan raises the due-soon and overdue alerts (design invoice-due-dates).
	if err := river.AddWorkerSafely(workers, ordersjobs.NewReceivableScanWorker(ordersadapters.NewReceivableScanRepository(pool, tx), ordersPolicyReplica, logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register orders receivable scan worker: %w", err)
	}
	handlers := orderssubscribers.Handlers(ordersAutoInvoiceSub, ordersConsignmentCreatedSub, ordersConsignmentDeliveredSub, ordersCancelCompensationSub, ordersPolicyChangedSub, ordersHeldRowsReleasedSub)
	handlers = append(handlers, orderssubscribers.DispatchSagaHandlers(ordersDispatchSagaSub)...)
	handlers = append(handlers, orderssubscribers.ChequeTokenHandlers(ordersChequeTokenSub)...)
	handlers = append(handlers, orderssubscribers.InvoiceReceivableHandlers(ordersInvoiceReceivableSub)...)
	handlers = append(handlers, orderssubscribers.TokenSagaHandlers(ordersTokenSagaSub)...)
	// An order sent back to quotation waits for Inventory to release its stock (apply credit plan 2 T8).
	handlers = append(handlers, orderssubscribers.StockReleasedHandlers(orderssubscribers.NewStockReleasedSubscriber(orderscommand.NewStockReleasedHandler(ordersOrderRepo)))...)
	// A confirmed order learns from Inventory whether its stock is held or short (W1 sales rules).
	handlers = append(handlers, orderssubscribers.StockAnswersHandlers(orderssubscribers.NewStockAnswersSubscriber(
		orderscommand.NewStockReservedHandler(tx, ordersOrderRepo, ordersadapters.NewBatchAllocations(pool, tx), time.Now),
		orderscommand.NewStockShortHandler(ordersOrderRepo, time.Now)))...)
	// A token receipt cancelled: the order applies the person's choice in its own transaction and records how it ended
	// (apply credit plan 2 T9, the receipt-cancel saga).
	handlers = append(handlers, orderssubscribers.ReceiptCancelledHandlers(orderssubscribers.NewReceiptCancelledSubscriber(
		orderscommand.NewApplyReceiptCancelHandler(tx, ordersOrderRepo, ordersadapters.NewReceiptOrderEffectRepository(pool, tx), ordersAccounts,
			ordersadapters.NewOrderMoney(pool, tx), time.Now, func() string { return ids.NewV7().String() })))...)
	return moduleWiring{
		handlers:  handlers,
		stalls:    ordersadapters.NewReceivableScanRepository(pool, tx).StallCounters(),
		periodics: []*river.PeriodicJob{ordersjobs.ReceivableScanPeriodicJob()},
	}, nil
}
