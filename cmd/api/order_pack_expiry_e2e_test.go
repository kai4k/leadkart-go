//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(), and
// every wait below is bounded by waitFor or a fixed settle window.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers
// against a real Postgres; virtual time cannot model that.

// arch-test:raw-sql-justified — the proof ages a batch past its printed month (no API moves a batch
// expiry) and reads dispatch rows (a different module's table) as the company.

// Review G2b R1: an order that holds stock past its printed expiry must not be
// packed, invoiced or dispatched. The Inventory consume refused the shipment but
// the invoice and the consignment note ran anyway, so the goods left on paper and
// the books said they had not. The pack is now refused up front.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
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
	pause  func()
	resume func()
	// replayer is the dead-letter replayer cmd/worker builds: it replays the handlers
	// this stack's handlers marked replay-safe, and no others.
	replayer *messaging.DeadLetterReplayer
}

// fulfilmentOptions shape the stack for a test that needs handlers to be late.
type fulfilmentOptions struct {
	// wrap may replace a handler (for example with one that blocks until a gate opens).
	wrap func(cqrs.EventHandler) cqrs.EventHandler
	// handlerTimeout is the per-attempt timeout (zero: the router default).
	handlerTimeout time.Duration
	// keep, when set, registers only the handlers it answers true for (by handler name).
	keep func(handlerName string) bool
	// extra handlers are registered after keep is applied (a test's own observers of the bus).
	extra []cqrs.EventHandler
	// shipLedger and shipBatches wrap what the dispatch saga's stock step reads and locks (a test makes two orders look at
	// the same batches in opposite orders, or hold each batch lock a moment).
	shipLedger  func(inventorycommand.ReservationLedger) inventorycommand.ReservationLedger
	shipBatches func(batch.Repository) batch.Repository
}

// startFulfilmentStack runs the production event path for an order's fulfilment:
// the outbox forwarder and a router with the subscribers cmd/worker registers for
// reserve, consume, auto-invoice and the consignment note, built the way
// cmd/worker builds them, on the bus cmd/worker uses ([messaging.NewPubSub]: a
// publish blocks until a handler has taken the message).
func startFulfilmentStack(t *testing.T, pool *pgxpool.Pool) *fulfilmentStack {
	t.Helper()
	return startFulfilmentStackWith(t, pool, fulfilmentOptions{})
}

func startFulfilmentStackWith(t *testing.T, pool *pgxpool.Pool, opts fulfilmentOptions) *fulfilmentStack {
	t.Helper()
	log := silentLogger()
	tx := pg.NewTransactor(pool)
	s := policyStack{
		pool:           pool,
		pubsub:         messaging.NewPubSub(watermill.NewSlogLogger(log)),
		tx:             tx,
		handlerTimeout: opts.handlerTimeout,
	}
	t.Cleanup(func() { _ = s.pubsub.Close() })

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
		}, time.Now, func() invoice.ID { return invoice.ID(ids.NewV7().String()) })
	attach := orderscommand.NewAttachConsignmentHandler(orderRepo)

	release := inventorysubscribers.NewReleaseStockSubscriber(
		inventorycommand.NewReleaseOrderStockHandler(tx, batches, movements, movements, time.Now, newMID),
		inventorycommand.NewReleaseReopenedOrderStockHandler(tx, inventoryRequests, batches, movements, movements, inventoryOutbox, time.Now, newMID), log)
	dispatchCancelled := dispatchsubscribers.NewOrderCancelledSubscriber(
		dispatchcommand.NewCancelForOrderHandler(tx, dispatchRepo, dispatchLock, dispatchCancellations, time.Now), log)
	dispatchOutcome := dispatchsubscribers.NewDispatchOutcomeSubscriber(
		dispatchcommand.NewCompleteDispatchHandler(dispatchRepo, time.Now), dispatchcommand.NewFailDispatchHandler(tx, dispatchRepo, dispatchLock, dispatchReopens, time.Now))

	// The dispatch saga (design X4E §2): Orders decides against its ledger, Inventory ships the hold against the
	// confirmed items, and the answers settle the order and the note. Built the way cmd/worker builds them.
	shipBatches, shipLedger := batch.Repository(batches), inventorycommand.ReservationLedger(movements)
	if opts.shipBatches != nil {
		shipBatches = opts.shipBatches(shipBatches)
	}
	if opts.shipLedger != nil {
		shipLedger = opts.shipLedger(shipLedger)
	}
	shipStarted := inventorysubscribers.NewOrderDispatchStartedSubscriber(inventorycommand.NewShipOrderForDispatchHandler(
		tx, inventoryRequests, shipBatches, movements, shipLedger, policy, inventoryOutbox, time.Now, newMID))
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
	handlers = append(handlers, inventorysubscribers.Handlers(reserve, release, nil, nil, shipStarted, nil, nil)...)
	handlers = append(handlers, dispatchsubscribers.Handlers(dispatchPacked, dispatchCancelled)...)
	handlers = append(handlers, dispatchsubscribers.DispatchOutcomeHandlers(dispatchOutcome)...)
	handlers = append(handlers, dispatchsubscribers.OrderReopenedHandlers(dispatchsubscribers.NewOrderReopenedSubscriber(
		dispatchcommand.NewWithdrawForReopenHandler(tx, dispatchRepo, dispatchLock, dispatchReopens)))...)
	// An order sent back to quotation waits for Inventory's release of its stock (apply credit plan 2 T8).
	handlers = append(handlers, orderssubscribers.StockReleasedHandlers(orderssubscribers.NewStockReleasedSubscriber(orderscommand.NewStockReleasedHandler(orderRepo)))...)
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
		Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx),
		Notes: orderscommand.MintCreditNoteDeps{CreditNotes: ordersadapters.NewCreditNoteRepository(pool, tx), Invoices: ordersadapters.NewInvoiceRepository(pool, tx),
			Allocator: ordersadapters.NewInvoiceNumberAllocator(pool), Now: time.Now,
			NewCreditNoteID: func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }},
		NewPaymentID: func() payment.ID { return payment.ID(ids.NewV7().String()) },
		NewReceiptID: func() receipt.ID { return receipt.ID(ids.NewV7().String()) },
		NewRefundID:  func() advancerefund.ID { return advancerefund.ID(ids.NewV7().String()) },
	}, time.Now)
	handlers = append(handlers, orderssubscribers.Handlers(
		orderssubscribers.NewAutoInvoiceSubscriber(invoiceOrder),
		orderssubscribers.NewConsignmentCreatedSubscriber(attach, log), nil, orderssubscribers.NewCancelCompensationSubscriber(settle), nil, nil)...)
	if opts.keep != nil {
		kept := handlers[:0]
		for _, h := range handlers {
			if opts.keep(h.HandlerName()) {
				kept = append(kept, h)
			}
		}
		handlers = kept
	}
	handlers = append(handlers, opts.extra...)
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
	if opts.wrap != nil {
		for i, h := range handlers {
			handlers[i] = opts.wrap(h)
		}
	}
	s.runRouter(t, handlers)

	var stop func()
	start := func() {
		forwarder, err := messaging.NewOutboxForwarder(pool, s.pubsub, watermill.NewSlogLogger(log))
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
	return &fulfilmentStack{pause: func() { stop() }, resume: start, replayer: replayer}
}

// confirmedOrderOn quotes, approves, pays the token and confirms an order of 10 units of
// the product through the API, and returns the order id and its path.
func confirmedOrderOn(t *testing.T, f e2eFixture, tok, productID, sku string) (orderID, orderPath string) {
	t.Helper()
	q := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.leadFor(t, tok),
		Items:          []ordersports.QuotationLineRequest{{ProductID: productID, Quantity: 10}}, // priced from the product master
	})
	if q.status != http.StatusCreated {
		t.Fatalf("create quotation: %d %s", q.status, q.body)
	}
	quoteID, _ := invObj(t, q.body)["quotation_id"].(string)
	ap := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quoteID+"/approve", tok, nil)
	if ap.status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.status, ap.body)
	}
	orderID, _ = invObj(t, ap.body)["order_id"].(string)
	orderPath = "/api/v1/orders/orders/" + orderID
	payToken(t, f, tok, orderID, 25000)
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/confirm", tok, nil); r.status != http.StatusOK {
		t.Fatalf("confirm: %d %s", r.status, r.body)
	}
	return orderID, orderPath
}

func TestE2E_Orders_AnOrderHoldingExpiredStockCannotBePackedInvoicedOrDispatched(t *testing.T) {
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "packexpired")
	tok := reg.AccessToken
	// The tables are row-level secured: direct statements run as the company.
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	productID := invCreateProduct(t, f, tok, "PACK-EXP", nil)
	now := time.Now().UTC()
	add := invAddBatch(t, f, tok, productID, "LOT-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	startFulfilmentStack(t, f.Pool)

	// Quote, approve, token payment, confirm: the confirm event reserves 10 of the 20.
	orderID, orderPath := confirmedOrderOn(t, f, tok, productID, "PACK-EXP")
	stock := func() (onHand, reserved float64) {
		b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
		onHand, _ = b["quantity_on_hand"].(float64)
		reserved, _ = b["quantity_reserved"].(float64)
		return onHand, reserved
	}
	waitFor(t, "the confirmed order reserves 10 units", func() bool { _, r := stock(); return r == 10 })

	// The batch's printed month passes while the units sit reserved.
	last := expiry.MonthEnd(now.Year(), now.Month()-1)
	inCompany(func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `UPDATE inventory.batches SET expiry_date = $2 WHERE id = $1`, batchID, last)
		if err == nil && tag.RowsAffected() != 1 {
			err = errors.New("the batch was not aged")
		}
		return err
	})

	ensureStockHeld(t, f, tok, orderPath)
	pack := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500})
	if pack.status != http.StatusConflict || errorCode(t, pack.body) != "order_stock_expired" {
		t.Fatalf("pack: %d %s; want 409 order_stock_expired", pack.status, pack.body)
	}

	// Give the worker every chance to run what a packed order would have started.
	time.Sleep(2 * time.Second) // arch-test:wait-justified — negative proof: nothing may happen, so there is no event to poll for; measured window for forwarder + router
	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, orderPath, tok, nil).body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ord.State != "confirmed" || ord.InvoiceID != "" {
		t.Fatalf("order state=%q invoice=%q; want confirmed with no invoice", ord.State, ord.InvoiceID)
	}
	if r := f.authedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil); r.status != http.StatusNotFound {
		t.Fatalf("invoice read: %d %s; want 404", r.status, r.body)
	}
	var notes int
	inCompany(func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM dispatch.consignment_notes WHERE order_id = $1`, orderID).Scan(&notes)
	})
	if notes != 0 {
		t.Fatalf("%d consignment notes; want none", notes)
	}
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("stock on hand %v reserved %v; want 20 and 10, untouched", onHand, reserved)
	}

	// Review G2d B1: a note made by hand for this order cannot be dispatched either: the
	// order has no invoice, and the invoice is refused on expired stock.
	mk := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if mk.status != http.StatusCreated {
		t.Fatalf("manual note: %d %s", mk.status, mk.body)
	}
	noteID, _ := invObj(t, mk.body)["consignment_note_id"].(string)
	dispatchRefusedWith(t, f, tok, noteID, "BDX-1", "order_not_invoiced")

	// The order is not stuck: it can still be cancelled.
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "stock expired", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.status, r.body)
	}
}

// Review G2c B1: the guard at the pack is not the last word. An order packed in time has
// its invoice and consignment events delivered later; when the printed month ends in
// between, the invoice must still be refused. The events here sit in the outbox while the
// month ends, and the bus is the production one. The order stays packed and can be cancelled;
// the refused events wait in the dead letters for a person.
func TestE2E_Orders_AnInvoiceEventArrivingAfterTheExpiryIssuesNoInvoice(t *testing.T) {
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "invlate")
	tok := reg.AccessToken
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	productID := invCreateProduct(t, f, tok, "INV-LATE", nil)
	now := time.Now().UTC()
	add := invAddBatch(t, f, tok, productID, "LOT-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	stack := startFulfilmentStack(t, f.Pool)

	orderID, orderPath := confirmedOrderOn(t, f, tok, productID, "INV-LATE")
	stock := func() (onHand, reserved float64) {
		b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
		onHand, _ = b["quantity_on_hand"].(float64)
		reserved, _ = b["quantity_reserved"].(float64)
		return onHand, reserved
	}
	waitFor(t, "the confirmed order reserves 10 units", func() bool { _, r := stock(); return r == 10 })

	// The pack is valid today, but its events are not delivered: the forwarder is stopped.
	ensureStockHeld(t, f, tok, orderPath)
	stack.pause()
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.status, r.body)
	}
	// The printed month ends, then the events arrive.
	last := expiry.MonthEnd(now.Year(), now.Month()-1)
	inCompany(func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `UPDATE inventory.batches SET expiry_date = $2 WHERE id = $1`, batchID, last)
		if err == nil && tag.RowsAffected() != 1 {
			err = errors.New("the batch was not aged")
		}
		return err
	})
	stack.resume()

	waitFor(t, "the auto-invoice is refused and dead-lettered", func() bool {
		return messagingtest.DeadLetterCount(t.Context(), t, f.Pool, orderssubscribers.HandlerAutoInvoice) == 1
	})
	time.Sleep(time.Second) // arch-test:wait-justified — negative proof: the remaining consumers have nothing to signal when they do nothing

	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, orderPath, tok, nil).body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ord.State != "packed" || ord.InvoiceID != "" {
		t.Fatalf("order state=%q invoice=%q; want packed with no invoice", ord.State, ord.InvoiceID)
	}
	if r := f.authedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil); r.status != http.StatusNotFound {
		t.Fatalf("invoice read: %d %s; want 404", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.status != http.StatusConflict || errorCode(t, r.body) != "order_stock_expired" {
		t.Fatalf("manual invoice: %d %s; want 409 order_stock_expired", r.status, r.body)
	}
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("stock on hand %v reserved %v; want 20 and 10, untouched", onHand, reserved)
	}
	// Review G2d B1: the pending note the late pack event created cannot leave the building.
	var noteID string
	inCompany(func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT id::text FROM dispatch.consignment_notes WHERE order_id = $1`, orderID).Scan(&noteID)
	})
	dispatchRefusedWith(t, f, tok, noteID, "BDX-1", "order_not_invoiced")
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "stock expired", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.status, r.body)
	}
}

// Review G2d B2: the expiry check and the invoice commit are one decision. An invoice that
// has passed the check and then waits on the order's row lock must be judged again when it
// gets the lock: the printed month can end while it waits, and an invoice must not commit
// on expired stock. Here the manual invoice waits behind a held lock on the order row, the
// month ends, the lock is released, and the invoice is refused.
func TestE2E_Orders_AnInvoiceWaitingOnTheOrderLockIsJudgedAfterTheLock(t *testing.T) {
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "invlock")
	tok := reg.AccessToken
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	productID := invCreateProduct(t, f, tok, "INV-LOCK", nil)
	now := time.Now().UTC()
	add := invAddBatch(t, f, tok, productID, "LOT-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	stack := startFulfilmentStack(t, f.Pool)
	orderID, orderPath := confirmedOrderOn(t, f, tok, productID, "INV-LOCK")
	waitFor(t, "the confirmed order reserves 10 units", func() bool {
		b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
		r, _ := b["quantity_reserved"].(float64)
		return r == 10
	})
	ensureStockHeld(t, f, tok, orderPath)
	stack.pause() // nothing invoices on its own: the manual route is the one under test
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.status, r.body)
	}

	// Hold the order row's lock.
	locked := make(chan struct{})
	release := make(chan struct{})
	held := make(chan struct{})
	go func() {
		defer close(held)
		_ = pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(_ context.Context, tx pgx.Tx) error { // arch-test:ignore-err — a failure shows as the timeout below
			if _, err := tx.Exec(t.Context(), `SELECT 1 FROM orders.orders WHERE id = $1 FOR UPDATE`, orderID); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	// The invoice starts now and waits on the lock.
	invoiced := make(chan httpResp, 1)
	go func() { invoiced <- f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil) }()
	waitFor(t, "the invoice waits on the order lock", func() bool {
		var n int
		inCompany(func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n)
		})
		return n > 0
	})

	// The printed month ends while it waits; then the lock is released.
	last := expiry.MonthEnd(now.Year(), now.Month()-1)
	inCompany(func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `UPDATE inventory.batches SET expiry_date = $2 WHERE id = $1`, batchID, last)
		if err == nil && tag.RowsAffected() != 1 {
			err = errors.New("the batch was not aged")
		}
		return err
	})
	close(release)
	<-held

	r := <-invoiced
	if r.status != http.StatusConflict || errorCode(t, r.body) != "order_stock_expired" {
		t.Fatalf("invoice that waited on the lock: %d %s; want 409 order_stock_expired", r.status, r.body)
	}
	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, orderPath, tok, nil).body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ord.State != "packed" || ord.InvoiceID != "" {
		t.Fatalf("order state=%q invoice=%q; want packed with no invoice", ord.State, ord.InvoiceID)
	}
}
