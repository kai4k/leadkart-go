//go:build integration

package hosttest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// fulfilmentStack is the running fulfilment event path. The forwarder can be stopped
// and started again, so a test can let events sit in the outbox and deliver them late.
type fulfilmentStack struct {
	Pause  func()
	Resume func()
	// replayer is the dead-letter replayer cmd/worker builds: it replays the handlers
	// this stack's handlers marked replay-safe, and no others.
	Replayer *messaging.DeadLetterReplayer
}

// fulfilmentOptions shape the stack for a test that needs handlers to be late.
type FulfilmentOptions struct {
	// wrap may replace a handler (for example with one that blocks until a gate opens).
	Wrap func(cqrs.EventHandler) cqrs.EventHandler
	// handlerTimeout is the per-attempt timeout (zero: the router default).
	HandlerTimeout time.Duration
	// keep, when set, registers only the handlers it answers true for (by handler name).
	Keep func(handlerName string) bool
	// extra handlers are registered after keep is applied (a test's own observers of the bus).
	Extra []cqrs.EventHandler
	// shipLedger and shipBatches wrap what the dispatch saga's stock step reads and locks (a test makes two orders look at
	// the same batches in opposite orders, or hold each batch lock a moment).
	ShipLedger  func(inventorycommand.ReservationLedger) inventorycommand.ReservationLedger
	ShipBatches func(batch.Repository) batch.Repository
}

// startFulfilmentStack runs the production event path for an order's fulfilment:
// the outbox forwarder and a router with the subscribers cmd/worker registers for
// reserve, consume, auto-invoice and the consignment note, built the way
// cmd/worker builds them, on the bus cmd/worker uses ([messaging.NewPubSub]: a
// publish blocks until a handler has taken the message).
func StartFulfilmentStack(t *testing.T, pool *pgxpool.Pool) *fulfilmentStack {
	t.Helper()
	return StartFulfilmentStackWith(t, pool, FulfilmentOptions{})
}

func StartFulfilmentStackWith(t *testing.T, pool *pgxpool.Pool, opts FulfilmentOptions) *fulfilmentStack {
	t.Helper()
	log := SilentLogger()
	tx := pg.NewTransactor(pool)
	s := PolicyStack{
		Pool:           pool,
		Pubsub:         messaging.NewPubSub(watermill.NewSlogLogger(log)),
		Tx:             tx,
		handlerTimeout: opts.HandlerTimeout,
	}
	t.Cleanup(func() { _ = s.Pubsub.Close() })

	// Inventory: reserve on confirm, release on cancel; the shipment is a step of the dispatch saga (below).
	batches := inventoryadapters.NewBatchRepository(pool, tx)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	policy := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	newMID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	inventoryRequests := inventoryadapters.NewStockRequestRepository(pool, tx)
	inventoryOutbox := inventoryadapters.NewOutboxEnqueuer()
	reserve := inventorysubscribers.NewReserveStockSubscriber(
		inventorycommand.NewReserveOrderStockHandler(tx, batches, movements, movements, inventoryRequests, inventoryOutbox, policy, time.Now, newMID), log)

	// Dispatch: a consignment note slot per packed order (refreshed by a newer pack; withdrawn when the order goes back to
	// quotation, apply credit plan 2 T8).
	dispatchRepo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	dispatchReopens, dispatchLock := dispatchadapters.NewOrderReopenRepository(pool), dispatchadapters.NewOrderNotesLocker(pool)
	dispatchCancellations := dispatchadapters.NewOrderCancellationRepository(pool)
	dispatchPacked := dispatchsubscribers.NewOrderPackedIngestor(
		dispatchcommand.NewCreateConsignmentNoteHandler(tx, dispatchRepo, dispatchLock, dispatchReopens, dispatchCancellations, time.Now,
			func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }))

	// Orders: auto-invoice on pack, dispatched on the consignment note.
	orderRepo := ordersadapters.NewOrderRepository(pool, tx)
	stockGuard := bridges.HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(
		movements, inventoryadapters.NewPolicyReplicaRepository(pool, tx), time.Now)}
	invoiceOrder := orderscommand.NewInvoiceOrderHandler(tx, orderRepo, ordersadapters.NewInvoiceRepository(pool, tx),
		ordersadapters.NewInvoiceNumberAllocator(pool), orderscommand.InvoiceOrderDeps{
			Stock: stockGuard, HeldGaps: bridges.HeldStockInvoiceGap{Held: inventoryquery.NewOrderHoldInvoiceGapHandler(movements)},
			Parties: bridges.NewSupplyStates(tx), Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Events: ordersadapters.NewOutboxEnqueuer(),
			Blocks: bridges.NewInvoiceParties(tx), Batches: ordersadapters.NewBatchAllocations(pool, tx),
		}, time.Now, func() invoice.ID { return invoice.ID(ids.NewV7().String()) })
	attach := orderscommand.NewAttachConsignmentHandler(orderRepo)

	release := inventorysubscribers.NewReleaseStockSubscriber(
		inventorycommand.NewReleaseOrderStockHandler(tx, batches, movements, movements, inventoryRequests, time.Now, newMID),
		inventorycommand.NewReleaseReopenedOrderStockHandler(tx, inventoryRequests, batches, movements, movements, inventoryOutbox, time.Now, newMID), log)
	dispatchCancelled := dispatchsubscribers.NewOrderCancelledSubscriber(
		dispatchcommand.NewCancelForOrderHandler(tx, dispatchRepo, dispatchLock, dispatchCancellations, time.Now), log)
	dispatchOutcome := dispatchsubscribers.NewDispatchOutcomeSubscriber(
		dispatchcommand.NewCompleteDispatchHandler(dispatchRepo, time.Now), dispatchcommand.NewFailDispatchHandler(tx, dispatchRepo, dispatchLock, dispatchReopens, time.Now))

	// The dispatch saga (design X4E §2): Orders decides against its ledger, Inventory ships the hold against the
	// confirmed items, and the answers settle the order and the note. Built the way cmd/worker builds them.
	shipBatches, shipLedger := batch.Repository(batches), inventorycommand.ReservationLedger(movements)
	if opts.ShipBatches != nil {
		shipBatches = opts.ShipBatches(shipBatches)
	}
	if opts.ShipLedger != nil {
		shipLedger = opts.ShipLedger(shipLedger)
	}
	shipStarted := inventorysubscribers.NewOrderDispatchStartedSubscriber(inventorycommand.NewShipOrderForDispatchHandler(
		tx, inventoryRequests, shipBatches, movements, shipLedger, policy, inventoryOutbox, time.Now, newMID))
	salesReturn := inventorysubscribers.NewSalesReturnRequestedSubscriber(inventorycommand.NewReceiveCustomerReturnHandler(
		tx, inventoryRequests, batches, movements, inventoryOutbox, time.Now, newMID))
	returnReversal := inventorysubscribers.NewSalesReturnReversalRequestedSubscriber(inventorycommand.NewReverseCustomerReturnHandler(
		tx, inventoryRequests, batches, movements, inventoryOutbox, time.Now, newMID))
	dispatchRequests := ordersadapters.NewDispatchRequestRepository(pool, tx)
	dispatchOutbox := ordersadapters.NewOutboxEnqueuer()
	ordersSaga := orderssubscribers.NewDispatchSagaSubscriber(
		orderscommand.NewStartDispatchHandler(tx, orderRepo, dispatchRequests, ordersadapters.NewCustomerAccountRepository(pool, tx), ordersadapters.NewGateFacts(pool, tx), dispatchOutbox, time.Now),
		orderscommand.NewConfirmDispatchHandler(tx, orderRepo, dispatchRequests, dispatchOutbox, time.Now),
		orderscommand.NewReverseDispatchHandler(tx, orderRepo, dispatchRequests, dispatchOutbox, time.Now))

	// The cheque token: a cleared cheque line is the order's token, taken (and given back) in the order's own transaction.
	payments := ordersadapters.NewPaymentRepository(pool, tx)
	chequeToken := orderssubscribers.NewChequeTokenSubscriber(
		orderscommand.NewTakeChequeTokenHandler(tx, orderRepo, payments, time.Now),
		orderscommand.NewReturnChequeTokenHandler(tx, orderRepo, payments, time.Now))

	var handlers []cqrs.EventHandler
	handlers = append(handlers, inventorysubscribers.Handlers(reserve, release, nil, nil, shipStarted, nil, nil, nil, nil, salesReturn, returnReversal, nil,
		inventorysubscribers.NewSalesReturnReversalAbandonedSubscriber(inventorycommand.NewAbandonStockRequestHandler(tx, inventoryRequests, inventoryOutbox, time.Now)))...)
	handlers = append(handlers, dispatchsubscribers.Handlers(dispatchPacked, dispatchCancelled)...)
	handlers = append(handlers, dispatchsubscribers.DispatchOutcomeHandlers(dispatchOutcome)...)
	handlers = append(handlers, dispatchsubscribers.OrderReopenedHandlers(dispatchsubscribers.NewOrderReopenedSubscriber(
		dispatchcommand.NewWithdrawForReopenHandler(tx, dispatchRepo, dispatchLock, dispatchReopens)))...)
	// An order sent back to quotation waits for Inventory's release of its stock (apply credit plan 2 T8).
	handlers = append(handlers, orderssubscribers.StockReleasedHandlers(orderssubscribers.NewStockReleasedSubscriber(orderscommand.NewStockReleasedHandler(orderRepo)))...)
	handlers = append(handlers, orderssubscribers.CustomerReturnReceivedHandlers(orderssubscribers.NewCustomerReturnReceivedSubscriber(
		orderscommand.NewMarkRestockedHandler(ordersadapters.NewCreditNoteRepository(pool, tx), time.Now)))...)
	notes := ordersadapters.NewCreditNoteRepository(pool, tx)
	reversal := orderscommand.ReverseCreditNoteDeps{NewRequestID: uuid.NewString,
		UOW: tx, Money: ordersadapters.NewCustomerAccountRepository(pool, tx), Restocks: notes,
		Openings: ordersadapters.NewOpeningReceivableRepository(pool, tx), Orders: orderRepo,
		Notes: orderscommand.MintCreditNoteDeps{Events: ordersadapters.NewOutboxEnqueuer(), CreditNotes: notes,
			Invoices: ordersadapters.NewInvoiceRepository(pool, tx), Allocator: ordersadapters.NewInvoiceNumberAllocator(pool), Now: time.Now,
			NewCreditNoteID: func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }},
	}
	handlers = append(handlers, orderssubscribers.CreditNoteReversalHandlers(orderssubscribers.NewCreditNoteReversalSubscriber(
		orderscommand.NewFinishCreditNoteReversalHandler(reversal), orderscommand.NewRefuseCreditNoteReversalHandler(notes)))...)
	handlers = append(handlers, orderssubscribers.StockAnswersHandlers(orderssubscribers.NewStockAnswersSubscriber(
		orderscommand.NewStockReservedHandler(tx, orderRepo, ordersadapters.NewBatchAllocations(pool, tx), time.Now),
		orderscommand.NewStockShortHandler(orderRepo, time.Now)))...)
	handlers = append(handlers, orderssubscribers.DispatchSagaHandlers(ordersSaga)...)
	handlers = append(handlers, orderssubscribers.ChequeTokenHandlers(chequeToken)...)
	// The invoice's money step: an issued invoice opens its receivable under the customer's money lock (apply credit plan 2
	// T3) and the order's held token is applied to it (T7). The token saga (T7): a receipt recorded for an order reaches the
	// order, and the money side holds or releases it on the answer.
	accounts, receipts := ordersadapters.NewCustomerAccountRepository(pool, tx), ordersadapters.NewReceiptRepository(pool, tx)
	tokens := orderscommand.TokenMoney{
		Receipts: receipts, Applications: ordersadapters.NewCreditApplicationRepository(pool, tx), Balances: ordersadapters.NewCreditBalances(pool, tx),
		Invoices: ordersadapters.NewInvoiceRepository(pool, tx), Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Now: time.Now,
		NewApplicationID: func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) },
	}
	handlers = append(handlers, orderssubscribers.InvoiceReceivableHandlers(orderssubscribers.NewInvoiceReceivableSubscriber(
		orderscommand.NewOpenInvoiceReceivableHandler(tx, accounts, ordersadapters.NewReceivableStore(pool, tx), tokens)))...)
	handlers = append(handlers, orderssubscribers.TokenSagaHandlers(orderssubscribers.NewTokenSagaSubscriber(
		orderscommand.NewAcceptTokenReceiptHandler(tx, orderRepo, receipts, ordersadapters.NewTokenAnswerRepository(pool, tx), ordersadapters.NewOutboxEnqueuer(), time.Now),
		orderscommand.NewHoldEarmarkHandler(tx, accounts, tokens),
		orderscommand.NewReleaseEarmarkHandler(tx, accounts, orderRepo, receipts, time.Now)))...)
	// A token receipt cancelled: the order applies the person's choice and records how it ended (T9).
	handlers = append(handlers, orderssubscribers.ReceiptCancelledHandlers(orderssubscribers.NewReceiptCancelledSubscriber(
		orderscommand.NewApplyReceiptCancelHandler(tx, orderRepo, ordersadapters.NewReceiptOrderEffectRepository(pool, tx), accounts,
			ordersadapters.NewOrderMoney(pool, tx), time.Now, func() string { return ids.NewV7().String() })))...)
	// A cancelled order's money: the cancel's settlement under the customer's money lock (T10), built as cmd/worker builds it.
	settle := orderscommand.NewSettleOrderCancellationHandler(tx, accounts, orderscommand.SettleOrderCancellationDeps{
		Orders: orderRepo, Settlements: ordersadapters.NewCancelSettlementRepository(pool, tx), Receipts: receipts, Payments: payments,
		Refunds: ordersadapters.NewAdvanceRefundRepository(pool, tx), Numbers: ordersadapters.NewDocumentNumberAllocator(pool),
		OnOrder: ordersadapters.NewOrderMoney(pool, tx), Receivables: ordersadapters.NewReceivableStore(pool, tx),
		Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx), Parties: bridges.NewInvoiceParties(tx),
		Notes: orderscommand.MintCreditNoteDeps{Events: ordersadapters.NewOutboxEnqueuer(), CreditNotes: ordersadapters.NewCreditNoteRepository(pool, tx), Invoices: ordersadapters.NewInvoiceRepository(pool, tx),
			Allocator: ordersadapters.NewInvoiceNumberAllocator(pool), Now: time.Now,
			NewCreditNoteID: func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }},
		NewPaymentID: func() payment.ID { return payment.ID(ids.NewV7().String()) },
		NewReceiptID: func() receipt.ID { return receipt.ID(ids.NewV7().String()) },
		NewRefundID:  func() advancerefund.ID { return advancerefund.ID(ids.NewV7().String()) },
	}, time.Now)
	handlers = append(handlers, orderssubscribers.Handlers(
		orderssubscribers.NewAutoInvoiceSubscriber(invoiceOrder, ordersadapters.NewPolicyReplicaRepository(pool, tx)),
		orderssubscribers.NewConsignmentCreatedSubscriber(attach, log), nil, nil, orderssubscribers.NewCancelCompensationSubscriber(settle), nil, nil)...)
	if opts.Keep != nil {
		kept := handlers[:0]
		for _, h := range handlers {
			if opts.Keep(h.HandlerName()) {
				kept = append(kept, h)
			}
		}
		handlers = kept
	}
	handlers = append(handlers, opts.Extra...)
	for _, h := range handlers {
		if h.HandlerName() == orderssubscribers.HandlerAcceptTokenReceipt {
			// a stack that carries the token saga: payToken starts no second one on the pool
			tokenSagaPools.Store(pool, true)
			t.Cleanup(func() { tokenSagaPools.Delete(pool) })
		}
	}
	carried := map[string]bool{}
	for _, h := range handlers {
		carried[h.HandlerName()] = true
	}
	if carried[inventorysubscribers.HandlerReserveStock] {
		// ensureStockHeld forges "held" on a stack that does not reserve: one that reserves must hear the answer too, or
		// a mis-wired stack would pass by forging it
		if !carried[orderssubscribers.HandlerStockReserved] {
			t.Fatalf("the stack carries %s without %s", inventorysubscribers.HandlerReserveStock, orderssubscribers.HandlerStockReserved)
		}
		// a stack that reserves and hears the answer: ensureStockHeld waits for it on the pool
		stockAnswerPools.Store(pool, true)
		t.Cleanup(func() { stockAnswerPools.Delete(pool) })
	}
	// The replayer is built from the handlers as registered, before a test wraps any.
	replayer := messaging.NewDeadLetterReplayer(pool, log, messaging.ReplaySafeHandlerNames(handlers))
	if opts.Wrap != nil {
		for i, h := range handlers {
			handlers[i] = opts.Wrap(h)
		}
	}
	s.RunRouter(t, handlers)

	var stop func()
	start := func() {
		forwarder, err := messaging.NewOutboxForwarder(pool, s.Pubsub, watermill.NewSlogLogger(log))
		if err != nil {
			t.Fatalf("messaging.NewOutboxForwarder: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Logf("forwarder: %v", err)
			}
		}()
		stop = func() { cancel(); <-done; _ = forwarder.Close(); stop = func() {} }
	}
	start()
	t.Cleanup(func() { stop() })
	return &fulfilmentStack{Pause: func() { stop() }, Resume: start, Replayer: replayer}
}

// confirmedOrderOn quotes, approves, pays the token and confirms an order of 10 units of
// the product through the API, and returns the order id and its path.
func ConfirmedOrderOn(t *testing.T, f HTTPFixture, tok, productID, sku string) (orderID, orderPath string) {
	t.Helper()
	q := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, tok),
		Items:          []ordersports.QuotationLineRequest{{ProductID: productID, Quantity: 10}}, // priced from the product master
	})
	if q.Status != http.StatusCreated {
		t.Fatalf("create quotation: %d %s", q.Status, q.Body)
	}
	quoteID, _ := InvObj(t, q.Body)["quotation_id"].(string)
	ap := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quoteID+"/approve", tok, nil)
	if ap.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.Status, ap.Body)
	}
	orderID, _ = InvObj(t, ap.Body)["order_id"].(string)
	orderPath = "/api/v1/orders/orders/" + orderID
	PayToken(t, f, tok, orderID, 25000)
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/confirm", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}
	return orderID, orderPath
}
