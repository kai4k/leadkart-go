//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// purchaseSagaStack is the running receipt and return saga path: Inventory takes a request in, Purchase settles
// the document on the answer. The forwarder can be stopped and started again, so a test can let a request sit in
// the outbox (the document stays Pending) and deliver it late.
type purchaseSagaStack struct {
	Pause  func()
	Resume func()
}

var purchaseSagaStacks sync.Map

// startPurchaseSagaStack runs the production outbox forwarder and a router with Inventory's two request handlers
// Purchase's four answer handlers and its bill-cancelled release, as cmd/worker wires them. It is started once per pool.
func StartPurchaseSagaStack(t *testing.T, pool *pgxpool.Pool) *purchaseSagaStack {
	t.Helper()
	if v, loaded := purchaseSagaStacks.Load(pool); loaded {
		return v.(*purchaseSagaStack)
	}
	log := SilentLogger()
	tx := pg.NewTransactor(pool)
	s := PolicyStack{Pool: pool, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log)), Tx: tx}
	t.Cleanup(func() { _ = s.Pubsub.Close() })

	// Inventory: the two requests of Purchase, decided once each in inventory.stock_requests.
	requests := inventoryadapters.NewStockRequestRepository(pool, tx)
	products := inventoryadapters.NewProductRepository(pool, tx)
	batches := inventoryadapters.NewBatchRepository(pool, tx)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	policy := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	outbox := inventoryadapters.NewOutboxEnqueuer()
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMoveID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	receiptRecorded := inventorysubscribers.NewGoodsReceiptRecordedSubscriber(inventorycommand.NewReceiveGoodsReceiptHandler(
		tx, requests, products, batches, movements, policy, outbox, time.Now, newBatchID, newMoveID))
	noteRecorded := inventorysubscribers.NewDebitNoteRecordedSubscriber(inventorycommand.NewReturnDebitNoteGoodsHandler(
		tx, requests, batches, movements, policy, outbox, time.Now, newMoveID))

	abandoned := inventorysubscribers.NewStockRequestAbandonedSubscriber(inventorycommand.NewAbandonStockRequestHandler(tx, requests, outbox, time.Now))

	cancelRequested := inventorysubscribers.NewGoodsReceiptCancelRequestedSubscriber(inventorycommand.NewReverseGoodsReceiptHandler(
		tx, requests, batches, movements, outbox, time.Now, newMoveID))

	// Purchase: the answers settle the pending document.
	receipts, orders, materials := purchaseadapters.NewGoodsReceiptRepository(pool, tx), purchaseadapters.NewPurchaseOrderRepository(pool, tx), purchaseadapters.NewMaterialRepository(pool, tx)
	bills, notes := purchaseadapters.NewBillRepository(pool, tx), purchaseadapters.NewDebitNoteRepository(pool, tx)
	newLedgerID := func() string { return ids.NewV7().String() }
	outcomes := purchasesubscribers.NewStockOutcomesSubscriber(
		purchasecommand.NewConfirmReceiptHandler(tx, purchaseadapters.NewMaterialLock(pool), receipts, materials, time.Now, newLedgerID),
		purchasecommand.NewFailReceiptHandler(tx, receipts, orders, time.Now),
		purchasecommand.NewIssueDebitNoteOnReturnHandler(tx, purchaseadapters.NewSupplierMoneyLock(pool), notes, time.Now),
		purchasecommand.NewFailDebitNoteHandler(tx, purchaseadapters.NewSupplierMoneyLock(pool), notes, bills, time.Now))

	cancels := purchasesubscribers.NewReceiptCancelSubscriber(purchasecommand.ReceiptCancelDeps{UoW: tx, Lock: purchaseadapters.NewMaterialLock(pool),
		Receipts: receipts, Orders: orders, Materials: materials, Now: time.Now, NewID: newLedgerID})

	var handlers []cqrs.EventHandler
	handlers = append(handlers, purchasesubscribers.ReceiptCancelHandlers(cancels)...)
	handlers = append(handlers, inventorysubscribers.Handlers(nil, nil, nil, nil, nil, receiptRecorded, noteRecorded, nil, cancelRequested, nil, nil, abandoned, nil)...)
	handlers = append(handlers, purchasesubscribers.StockOutcomeHandlers(outcomes)...)
	handlers = append(handlers, purchasesubscribers.BillCancelledHandlers(purchasesubscribers.NewBillCancelledSubscriber(
		purchasecommand.NewReleaseReceiptBillingHandler(receipts, time.Now)))...)
	s.RunRouter(t, handlers)

	st := &purchaseSagaStack{}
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
	st.Pause, st.Resume = func() { stop() }, start
	purchaseSagaStacks.Store(pool, st)
	return st
}

// waitStatus polls the document until its status is want, and returns it.
func (r PurchaseRig) WaitStatus(t *testing.T, path, want string) map[string]any {
	t.Helper()
	var doc map[string]any
	WaitFor(t, path+" to be "+want, func() bool {
		doc = r.Get(t, path)
		return doc["status"] == want
	})
	return doc
}

// postReceipt posts the receipt and requires 201 with the status the answer names; it returns the receipt id.
func (r PurchaseRig) PostReceipt(t *testing.T, req purchaseports.GoodsReceiptRequest, wantStatus string) string {
	t.Helper()
	st, out := r.Post(t, "/goods-receipts", req)
	if st != http.StatusCreated || out["status"] != wantStatus {
		t.Fatalf("post receipt: %d %v, want 201 with status %s", st, out, wantStatus)
	}
	id, _ := out["id"].(string)
	return id
}

// batchStock reads the units a batch holds free and in quarantine.
func (r PurchaseRig) BatchStock(t *testing.T, batchID string) (onHand, quarantined int64) {
	t.Helper()
	x := r.F.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, r.Tok, nil)
	var dto invports.BatchDto
	if err := json.Unmarshal(x.Body, &dto); err != nil || x.Status != http.StatusOK {
		t.Fatalf("read batch: %d %s %v", x.Status, x.Body, err)
	}
	return dto.QuantityOnHand, dto.QuantityQuarantined
}

// requestsOf counts the requests Inventory decided for the source (a receipt or a debit note id).
func (r PurchaseRig) RequestsOf(t *testing.T, source string) int {
	t.Helper()
	return int(OwnerRead(t, r.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountStockRequestsOfSource(ctx, source)
	}))
}

// inventoryCount runs one Inventory count probe in the company's transaction.
func (r PurchaseRig) InventoryCount(t *testing.T, probe func(tx pgx.Tx) (int, error)) (n int) {
	t.Helper()
	if err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Reg.TenantID), func(_ context.Context, tx pgx.Tx) (err error) {
		n, err = probe(tx)
		return err
	}); err != nil {
		t.Fatalf("count in Inventory: %v", err)
	}
	return n
}

// returnableNote receives 60 units, bills 40 of them, sets 10 apart and issues an expired-goods debit note for them.
// The caller decides whether the answer may flow.
func (r PurchaseRig) BilledBatch(t *testing.T) (batchID, billID string) {
	t.Helper()
	po := r.PlacedOrder(t)
	grn := r.PostReceipt(t, r.Receipt(po, 60, 6, 0), "pending")
	r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	batchID, _, _ = r.BatchOf(t, grn)
	total := int64(210000)
	st, out := r.Post(t, "/bills", purchaseports.BillRequest{SupplierID: r.SupplierID, InvoiceNo: "INV/0042", BillDate: PurchaseToday(),
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}})
	if st != http.StatusCreated {
		t.Fatalf("post bill: %d %v", st, out)
	}
	billID, _ = out["id"].(string)
	if mv := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.Tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"}); mv.Status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.Status, mv.Body)
	}
	return batchID, billID
}

func (r PurchaseRig) ExpiredNote(batchID, billID string) purchaseports.DebitNoteRequest {
	return purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, BillID: billID, Reason: "expired",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: r.ProductID, BatchID: batchID, Qty: 10}}}
}
