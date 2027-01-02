package service

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// NewSubscribers builds Orders' saga subscribers over the same neighbours as [NewApplication].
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
func NewSubscribers(p Platform, n Neighbours) []cqrs.EventHandler {
	pool, tx, now, logger := p.Pool, p.Tx, p.clock(), p.Log
	ordersOrderRepo := ordersadapters.NewOrderRepository(pool, tx)
	ordersInvoiceRepo := ordersadapters.NewInvoiceRepository(pool, tx)
	ordersCreditNoteRepo := ordersadapters.NewCreditNoteRepository(pool, tx)
	ordersAllocator := ordersadapters.NewInvoiceNumberAllocator(pool)
	newOrdersInvoiceID := func() invoice.ID { return invoice.ID(ids.NewV7().String()) }
	newOrdersCreditNoteID := func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }
	// It also asks what invoicing needs of the parties (Identity's company, CRM's lead) and of the held
	// batches (an MRP): an imported record may miss a field (completeness).
	ordersInvoiceOrder := orderscommand.NewInvoiceOrderHandler(tx, ordersOrderRepo, ordersInvoiceRepo, ordersAllocator, orderscommand.InvoiceOrderDeps{
		Stock: n.Stock, HeldGaps: n.HeldGaps,
		Parties: n.SupplyStates, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Events: ordersadapters.NewOutboxEnqueuer(),
		Blocks: n.InvoiceParties, Batches: ordersadapters.NewBatchAllocations(pool, tx),
	}, now, newOrdersInvoiceID)
	ordersAttach := orderscommand.NewAttachConsignmentHandler(ordersOrderRepo)
	ordersDeliver := orderscommand.NewMarkOrderDeliveredHandler(ordersOrderRepo)
	ordersAccounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	// The dispatch saga (design X4E §2): Dispatch asks, Orders decides against its ledger and hands the
	// confirmed items to Inventory, and Inventory's answer settles the order.
	ordersDispatchRequests := ordersadapters.NewDispatchRequestRepository(pool, tx)
	ordersDispatchOutbox := ordersadapters.NewOutboxEnqueuer()
	ordersDispatchSagaSub := orderssubscribers.NewDispatchSagaSubscriber(
		orderscommand.NewStartDispatchHandler(tx, ordersOrderRepo, ordersDispatchRequests, ordersAccounts, ordersadapters.NewGateFacts(pool, tx), ordersDispatchOutbox, now),
		orderscommand.NewConfirmDispatchHandler(tx, ordersOrderRepo, ordersDispatchRequests, ordersDispatchOutbox, now),
		orderscommand.NewReverseDispatchHandler(tx, ordersOrderRepo, ordersDispatchRequests, ordersDispatchOutbox, now))
	ordersConsignmentCreatedSub := orderssubscribers.NewConsignmentCreatedSubscriber(ordersAttach, logger)
	ordersConsignmentDeliveredSub := orderssubscribers.NewConsignmentDeliveredSubscriber(ordersAttach, ordersDeliver, logger)
	ordersDeliveryCorrectedSub := orderssubscribers.NewConsignmentDeliveryCorrectedSubscriber(orderscommand.NewUndoOrderDeliveryHandler(ordersOrderRepo))
	// companysettings.policy_changed.v1 -> Orders' replica of the company commerce
	// policy (ADR 0070): stored only when the version is newer, so replay is harmless.
	ordersPolicyReplica := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	ordersAutoInvoiceSub := orderssubscribers.NewAutoInvoiceSubscriber(ordersInvoiceOrder, ordersPolicyReplica)
	ordersStandingSub := orderssubscribers.NewCustomerStandingSubscriber(orderscommand.NewCustomerStanding(
		tx, ordersadapters.NewCustomerStandingRepository(pool, tx), ordersadapters.NewOutboxEnqueuer(), now))
	ordersPolicyChangedSub := orderssubscribers.NewPolicyChangedSubscriber(
		orderscommand.NewApplyPolicyHandler(tx, ordersPolicyReplica))

	// imports.held_rows_released.v1 -> the held rows of Orders' import kinds, retried (the cascade). The
	// readers it needs from CRM and the Import inbox are bound by the composition root.
	ordersImportAccounts := orderscommand.NewImportCustomerAccountsHandler(tx, n.CustomerKeys, ordersAccounts,
		n.HeldRows, ordersadapters.NewOutboxEnqueuer(), now, ids.NewV7)
	ordersImportReceivables := orderscommand.NewImportOpeningReceivablesHandler(tx, ordersadapters.NewOpeningReceivableRepository(pool, tx),
		ordersAccounts, ordersPolicyReplica, n.HeldRows, ordersadapters.NewOutboxEnqueuer(), now,
		func() string { return ids.NewV7().String() }, ids.NewV7)
	ordersHeldRowsReleasedSub := orderssubscribers.NewHeldRowsReleasedSubscriber(&ordersImportAccounts, &ordersImportReceivables, logger)

	// The cheque token (apply credit plan 2 T2): a money write never moves an order; the order takes a cleared cheque line
	// as its token, or gives it back, in its own transaction.
	ordersPayments := ordersadapters.NewPaymentRepository(pool, tx)
	ordersChequeTokenSub := orderssubscribers.NewChequeTokenSubscriber(
		orderscommand.NewTakeChequeTokenHandler(tx, ordersOrderRepo, ordersPayments, now),
		orderscommand.NewReturnChequeTokenHandler(tx, ordersOrderRepo, ordersPayments, now))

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
			Receivables: ordersadapters.NewReceivableStore(pool, tx), Terms: ordersPolicyReplica, Parties: n.InvoiceParties,
			Notes: orderscommand.MintCreditNoteDeps{Events: ordersadapters.NewOutboxEnqueuer(), CreditNotes: ordersCreditNoteRepo, Invoices: ordersInvoiceRepo, Allocator: ordersAllocator,
				Now: now, NewCreditNoteID: newOrdersCreditNoteID},
			NewPaymentID: func() payment.ID { return payment.ID(ids.NewV7().String()) },
			NewReceiptID: func() receipt.ID { return receipt.ID(ids.NewV7().String()) },
			NewRefundID:  func() advancerefund.ID { return advancerefund.ID(ids.NewV7().String()) },
		}, now))
	ordersTokens := orderscommand.TokenMoney{
		Receipts: ordersReceipts, Applications: ordersadapters.NewCreditApplicationRepository(pool, tx),
		Balances: ordersadapters.NewCreditBalances(pool, tx), Invoices: ordersInvoiceRepo, Terms: ordersPolicyReplica, Now: now,
		NewApplicationID: func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) },
	}
	ordersInvoiceReceivableSub := orderssubscribers.NewInvoiceReceivableSubscriber(
		orderscommand.NewOpenInvoiceReceivableHandler(tx, ordersAccounts, ordersadapters.NewReceivableStore(pool, tx), ordersTokens))
	ordersTokenSagaSub := orderssubscribers.NewTokenSagaSubscriber(
		orderscommand.NewAcceptTokenReceiptHandler(tx, ordersOrderRepo, ordersReceipts, ordersadapters.NewTokenAnswerRepository(pool, tx),
			ordersadapters.NewOutboxEnqueuer(), now),
		orderscommand.NewHoldEarmarkHandler(tx, ordersAccounts, ordersTokens),
		orderscommand.NewReleaseEarmarkHandler(tx, ordersAccounts, ordersOrderRepo, ordersReceipts, now))

	handlers := orderssubscribers.Handlers(ordersAutoInvoiceSub, ordersConsignmentCreatedSub, ordersConsignmentDeliveredSub, ordersDeliveryCorrectedSub, ordersCancelCompensationSub, ordersPolicyChangedSub, ordersHeldRowsReleasedSub)
	handlers = append(handlers, orderssubscribers.CustomerStandingHandlers(ordersStandingSub)...)
	handlers = append(handlers, orderssubscribers.DispatchSagaHandlers(ordersDispatchSagaSub)...)
	handlers = append(handlers, orderssubscribers.ChequeTokenHandlers(ordersChequeTokenSub)...)
	handlers = append(handlers, orderssubscribers.InvoiceReceivableHandlers(ordersInvoiceReceivableSub)...)
	handlers = append(handlers, orderssubscribers.TokenSagaHandlers(ordersTokenSagaSub)...)
	// An order sent back to quotation waits for Inventory to release its stock (apply credit plan 2 T8).
	handlers = append(handlers, orderssubscribers.StockReleasedHandlers(orderssubscribers.NewStockReleasedSubscriber(orderscommand.NewStockReleasedHandler(ordersOrderRepo)))...)
	// A credit note that takes goods back waits until Inventory says it received them.
	handlers = append(handlers, orderssubscribers.CustomerReturnReceivedHandlers(orderssubscribers.NewCustomerReturnReceivedSubscriber(
		orderscommand.NewMarkRestockedHandler(ordersadapters.NewCreditNoteRepository(pool, tx), now)))...)
	// A reversed return gets its debit note once Inventory has taken the goods out again.
	reversal := orderscommand.ReverseCreditNoteDeps{NewRequestID: uuid.NewString,
		UOW: tx, Money: ordersAccounts, Restocks: ordersCreditNoteRepo, Openings: ordersadapters.NewOpeningReceivableRepository(pool, tx), Orders: ordersOrderRepo,
		Notes: orderscommand.MintCreditNoteDeps{Events: ordersadapters.NewOutboxEnqueuer(), CreditNotes: ordersCreditNoteRepo, Invoices: ordersInvoiceRepo,
			Allocator: ordersAllocator, Now: now, NewCreditNoteID: newOrdersCreditNoteID},
	}
	handlers = append(handlers, orderssubscribers.CreditNoteReversalHandlers(orderssubscribers.NewCreditNoteReversalSubscriber(
		orderscommand.NewFinishCreditNoteReversalHandler(reversal), orderscommand.NewRefuseCreditNoteReversalHandler(ordersCreditNoteRepo)))...)
	// A confirmed order learns from Inventory whether its stock is held or short (W1 sales rules).
	handlers = append(handlers, orderssubscribers.StockAnswersHandlers(orderssubscribers.NewStockAnswersSubscriber(
		orderscommand.NewStockReservedHandler(tx, ordersOrderRepo, ordersadapters.NewBatchAllocations(pool, tx), now),
		orderscommand.NewStockShortHandler(ordersOrderRepo, now)))...)
	// A token receipt cancelled: the order applies the person's choice in its own transaction and records how it ended
	// (apply credit plan 2 T9, the receipt-cancel saga).
	handlers = append(handlers, orderssubscribers.ReceiptCancelledHandlers(orderssubscribers.NewReceiptCancelledSubscriber(
		orderscommand.NewApplyReceiptCancelHandler(tx, ordersOrderRepo, ordersadapters.NewReceiptOrderEffectRepository(pool, tx), ordersAccounts,
			ordersadapters.NewOrderMoney(pool, tx), now, func() string { return ids.NewV7().String() })))...)
	return handlers
}
