//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
// Postgres; virtual time cannot model that.
//
// arch-test:raw-sql-reason — the proofs read the requests Inventory decided and age a request past the
// stall clock: no API lists the ledger, and none moves a document's request time.

// The receipt and return sagas of Purchase end to end (design X4E §3, §4, §6): a goods receipt and a debit note
// that returns goods are saved Pending, Inventory answers by event on the production outbox, forwarder and
// router, and the document ends Received / Issued or Failed with its reason.

package main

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

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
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
	pause  func()
	resume func()
}

var purchaseSagaStacks sync.Map // *pgxpool.Pool -> *purchaseSagaStack

// startPurchaseSagaStack runs the production outbox forwarder and a router with Inventory's two request handlers
// Purchase's four answer handlers and its bill-cancelled release, as cmd/worker wires them. It is started once per pool.
func startPurchaseSagaStack(t *testing.T, pool *pgxpool.Pool) *purchaseSagaStack {
	t.Helper()
	if v, loaded := purchaseSagaStacks.Load(pool); loaded {
		return v.(*purchaseSagaStack)
	}
	log := silentLogger()
	tx := pg.NewTransactor(pool)
	s := policyStack{pool: pool, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log)), tx: tx}
	t.Cleanup(func() { _ = s.pubsub.Close() })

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

	// Purchase: the answers settle the pending document.
	receipts, orders, materials := purchaseadapters.NewGoodsReceiptRepository(pool, tx), purchaseadapters.NewPurchaseOrderRepository(pool, tx), purchaseadapters.NewMaterialRepository(pool, tx)
	bills, notes := purchaseadapters.NewBillRepository(pool, tx), purchaseadapters.NewDebitNoteRepository(pool, tx)
	newLedgerID := func() string { return ids.NewV7().String() }
	outcomes := purchasesubscribers.NewStockOutcomesSubscriber(
		purchasecommand.NewConfirmReceiptHandler(tx, purchaseadapters.NewMaterialLock(pool), receipts, materials, time.Now, newLedgerID),
		purchasecommand.NewFailReceiptHandler(tx, receipts, orders, time.Now),
		purchasecommand.NewIssueDebitNoteOnReturnHandler(tx, purchaseadapters.NewSupplierMoneyLock(pool), notes, time.Now),
		purchasecommand.NewFailDebitNoteHandler(tx, purchaseadapters.NewSupplierMoneyLock(pool), notes, bills, time.Now))

	var handlers []cqrs.EventHandler
	handlers = append(handlers, inventorysubscribers.Handlers(nil, nil, nil, nil, nil, receiptRecorded, noteRecorded)...)
	handlers = append(handlers, purchasesubscribers.StockOutcomeHandlers(outcomes)...)
	handlers = append(handlers, purchasesubscribers.BillCancelledHandlers(purchasesubscribers.NewBillCancelledSubscriber(
		purchasecommand.NewReleaseReceiptBillingHandler(receipts, time.Now)))...)
	s.runRouter(t, handlers)

	st := &purchaseSagaStack{}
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
	st.pause, st.resume = func() { stop() }, start
	purchaseSagaStacks.Store(pool, st)
	return st
}

// waitStatus polls the document until its status is want, and returns it.
func (r purchaseRig) waitStatus(t *testing.T, path, want string) map[string]any {
	t.Helper()
	var doc map[string]any
	waitFor(t, path+" to be "+want, func() bool {
		doc = r.get(t, path)
		return doc["status"] == want
	})
	return doc
}

// postReceipt posts the receipt and requires 201 with the status the answer names; it returns the receipt id.
func (r purchaseRig) postReceipt(t *testing.T, req purchaseports.GoodsReceiptRequest, wantStatus string) string {
	t.Helper()
	st, out := r.post(t, "/goods-receipts", req)
	if st != http.StatusCreated || out["status"] != wantStatus {
		t.Fatalf("post receipt: %d %v, want 201 with status %s", st, out, wantStatus)
	}
	id, _ := out["id"].(string)
	return id
}

// batchStock reads the units a batch holds free and in quarantine.
func (r purchaseRig) batchStock(t *testing.T, batchID string) (onHand, quarantined int64) {
	t.Helper()
	x := r.f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, r.tok, nil)
	var dto invports.BatchDto
	if err := json.Unmarshal(x.body, &dto); err != nil || x.status != http.StatusOK {
		t.Fatalf("read batch: %d %s %v", x.status, x.body, err)
	}
	return dto.QuantityOnHand, dto.QuantityQuarantined
}

// requestsOf counts the requests Inventory decided for the source (a receipt or a debit note id).
func (r purchaseRig) requestsOf(t *testing.T, source string) int {
	t.Helper()
	return ownerCount(t, r.f.Pool, `SELECT count(*) FROM inventory.stock_requests WHERE source_id = $1`, source)
}

// inventoryCount runs one Inventory count probe in the company's transaction.
func (r purchaseRig) inventoryCount(t *testing.T, probe func(tx pgx.Tx) (int, error)) (n int) {
	t.Helper()
	if err := pg.NewTransactor(r.f.Pool).WithinTxPgxTenant(t.Context(), r.reg.TenantID, func(_ context.Context, tx pgx.Tx) (err error) {
		n, err = probe(tx)
		return err
	}); err != nil {
		t.Fatalf("count in Inventory: %v", err)
	}
	return n
}

// ageRequest moves a document's request time back, as if Inventory had not answered for that long.
func ageRequest(t *testing.T, pool *pgxpool.Pool, table, id string, by time.Duration) {
	t.Helper()
	dsn, _ := ownerDSNs.Load(pool)
	conn, err := pgx.Connect(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if _, err := conn.Exec(t.Context(), `UPDATE purchase.`+table+` SET requested_at = requested_at - make_interval(secs => $2) WHERE id = $1`, id, by.Seconds()); err != nil {
		t.Fatalf("age the request: %v", err)
	}
}

func TestE2E_GoodsReceiptSaga_ReceivedTakesStockIn(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	po := r.placedOrder(t)

	// a batch printed to expire this month (the default stop) is received with Inventory's warning, never refused
	req := r.receipt(po, 60, 6, 3)
	req.Lines[0].ExpiryDate = expiry.MonthEnd(purchaseDay().Year(), purchaseDay().Month()).Format(time.DateOnly)
	st, ans := r.post(t, "/goods-receipts", req)
	if st != http.StatusCreated || ans["status"] != "pending" {
		t.Fatalf("post receipt: %d %v, want 201 pending", st, ans)
	}
	if w, _ := ans["warnings"].([]any); len(w) != 1 || w[0] != "past_sellable_cutoff" {
		t.Fatalf("warnings %v, want [past_sellable_cutoff] (the judge answered before the post)", ans["warnings"])
	}
	grn, _ := ans["id"].(string)
	doc := r.waitStatus(t, "/goods-receipts/"+grn, "received")
	if doc["stalled"] != false || doc["failure"] != nil {
		t.Fatalf("a received receipt is neither stalled nor failed: %v", doc)
	}
	_, onHand, _ := r.batchOf(t, grn)
	if onHand != 66 {
		t.Fatalf("batch on hand %d, want 66 (60 accepted + 6 free)", onHand)
	}
	if got := r.get(t, "/orders/"+po)["state"]; got != "part_received" {
		t.Fatalf("order state %v, want part_received", got)
	}
	if n := r.requestsOf(t, grn); n != 1 {
		t.Fatalf("Inventory decided %d requests for the receipt, want 1", n)
	}
}

func TestE2E_GoodsReceiptSaga_InventoryRefusalFailsTheReceiptAndReversesTheOrder(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	po := r.placedOrder(t)

	// the request waits in the outbox while the product goes inactive: Inventory refuses what the judge accepted
	stack.pause()
	grn := r.postReceipt(t, r.receipt(po, 60, 0, 0), "pending")
	if got := r.get(t, "/orders/"+po)["state"]; got != "part_received" {
		t.Fatalf("a pending receipt holds its quantities on the order: state %v", got)
	}
	if d := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+r.productID+"/deactivate", r.tok, nil); d.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", d.status, d.body)
	}
	stack.resume()

	doc := r.waitStatus(t, "/goods-receipts/"+grn, "failed")
	f, _ := doc["failure"].(map[string]any)
	if f["code"] != "product_inactive" || f["line_no"] != float64(1) || f["failed_at"] == nil {
		t.Fatalf("failure %v, want product_inactive on line 1", f)
	}
	if doc["number"] != "GRN-0001" {
		t.Fatalf("a failed receipt keeps its number: %v", doc["number"])
	}
	if got := r.get(t, "/orders/"+po)["state"]; got != "placed" {
		t.Fatalf("order state %v, want placed again (the received quantities are released)", got)
	}
	// the refusal left nothing in Inventory: no batch, no movement
	if n := r.inventoryCount(t, func(tx pgx.Tx) (int, error) {
		return inventorytest.CountBatchesOfProduct(t.Context(), tx, r.productID)
	}); n != 0 {
		t.Fatalf("a refused receipt left %d batches", n)
	}
	if n := r.inventoryCount(t, func(tx pgx.Tx) (int, error) {
		return inventorytest.CountMovementsOfProduct(t.Context(), tx, tenant.ID(r.reg.TenantID), r.productID)
	}); n != 0 {
		t.Fatalf("a refused receipt left %d stock movements", n)
	}
	// a failed receipt is final: it is never billable and never in the to-bill list
	if items, _ := r.get(t, "/goods-receipts?to_bill=true")["items"].([]any); len(items) != 0 {
		t.Fatalf("a failed receipt is listed to bill: %v", items)
	}
}

func TestE2E_GoodsReceiptSaga_APendingReceiptIsNotBillable(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	po := r.placedOrder(t)

	stack.pause()
	grn := r.postReceipt(t, r.receipt(po, 40, 0, 0), "pending")
	total := int64(210000)
	bill := purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/9001", BillDate: purchaseToday(),
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}}
	if st, out := r.post(t, "/bills", bill); st != http.StatusConflict || codeOf(out) != "receipt_not_received" {
		t.Fatalf("bill on a pending receipt: %d %v, want 409 receipt_not_received", st, out)
	}
	if items, _ := r.get(t, "/goods-receipts?to_bill=true")["items"].([]any); len(items) != 0 {
		t.Fatalf("a pending receipt is listed to bill: %v", items)
	}
	stack.resume()
	r.waitStatus(t, "/goods-receipts/"+grn, "received")
	if items, _ := r.get(t, "/goods-receipts?to_bill=true")["items"].([]any); len(items) != 1 {
		t.Fatalf("a received receipt is listed to bill: %v", items)
	}
}

func TestE2E_GoodsReceiptSaga_AMaterialOnlyReceiptIsReceivedAtOnce(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	st, mat := r.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton 10x10"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: intPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, mat)
	}
	materialID, _ := mat["id"].(string)
	req := purchaseports.GoodsReceiptRequest{SupplierID: r.supplierID, SupplierRef: "CH-M1", ReceivedOn: purchaseToday(),
		Lines: []purchaseports.ReceiptLineRequest{{Kind: "material", ItemID: materialID, ReceivedQty: 300, RatePaise: 200}}}
	// no medicine line takes units: nothing to ask Inventory, so the receipt is received in the same answer
	grn := r.postReceipt(t, req, "received")
	if got := r.get(t, "/goods-receipts/"+grn)["status"]; got != "received" {
		t.Fatalf("status %v, want received", got)
	}
	if got := r.get(t, "/materials/"+materialID)["quantity_on_hand"]; got != float64(300) {
		t.Fatalf("material on hand %v, want 300 at once", got)
	}
	if n := r.requestsOf(t, grn); n != 0 {
		t.Fatalf("Inventory was asked %d times for a receipt that takes no units", n)
	}
}

// X4E-5 ruling (carried review item): a product line whose every unit is rejected takes no units, so it is not
// judged and creates no batch (never an already-expired zero-unit batch); a receipt of such lines is received at once.
func TestE2E_GoodsReceiptSaga_AllRejectedCreatesNoBatchAndIsReceivedAtOnce(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	po := r.placedOrder(t)
	req := r.receipt(po, 0, 0, 12)
	req.SupplierRef = "CH-ZERO"
	grn := r.postReceipt(t, req, "received")
	lines, _ := r.get(t, "/goods-receipts/"+grn)["lines"].([]any)
	if id, _ := lines[0].(map[string]any)["batch_id"].(string); id != "" {
		t.Fatalf("an all-rejected line has batch %q, want none", id)
	}
	if n := r.requestsOf(t, grn); n != 0 {
		t.Fatalf("Inventory was asked %d times for a line that takes no units", n)
	}
	if got := r.get(t, "/goods-receipts/"+grn)["billing"]; got != "nothing_to_bill" {
		t.Fatalf("billing %v, want nothing_to_bill", got)
	}
}

func TestE2E_GoodsReceiptSaga_LineRefusalsStayImmediate(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	po := r.placedOrder(t)

	future := r.receipt(po, 5, 0, 0)
	future.Lines[0].MfgDate = purchaseDay().AddDate(0, 1, 0).Format(time.DateOnly)
	if st, out := r.post(t, "/goods-receipts", future); st != http.StatusUnprocessableEntity || codeOf(out) != "invalid_batch" {
		t.Fatalf("future manufacture date: %d %v, want an immediate 422 invalid_batch", st, out)
	}
	if items, _ := r.get(t, "/goods-receipts")["items"].([]any); len(items) != 0 {
		t.Fatalf("a refused line left a receipt behind: %v", items)
	}
	if got := r.get(t, "/orders/"+po)["state"]; got != "placed" {
		t.Fatalf("a refused line moved the order to %v", got)
	}
}

func TestE2E_GoodsReceiptSaga_RedeliveredRequestReceivesOnce(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	po := r.placedOrder(t)

	// the request sits in the outbox; "Try again" sends it a second time before the first is delivered
	stack.pause()
	grn := r.postReceipt(t, r.receipt(po, 60, 6, 0), "pending")
	if st, out := r.post(t, "/goods-receipts/"+grn+"/retry", nil); st != http.StatusOK || out["status"] != "pending" {
		t.Fatalf("retry: %d %v, want 200 with the pending receipt", st, out)
	}
	stack.resume()

	r.waitStatus(t, "/goods-receipts/"+grn, "received")
	_, onHand, _ := r.batchOf(t, grn)
	if onHand != 66 {
		t.Fatalf("batch on hand %d after two deliveries, want 66 (received once)", onHand)
	}
	if n := r.requestsOf(t, grn); n != 1 {
		t.Fatalf("Inventory decided %d requests, want 1", n)
	}
	// a receipt that is no longer pending cannot be retried
	if st, out := r.post(t, "/goods-receipts/"+grn+"/retry", nil); st != http.StatusConflict || codeOf(out) != "not_pending" {
		t.Fatalf("retry of a received receipt: %d %v, want 409 not_pending", st, out)
	}
}

// returnableNote receives 60 units, bills 40 of them, sets 10 apart and issues an expired-goods debit note for them.
// The caller decides whether the answer may flow.
func (r purchaseRig) billedBatch(t *testing.T) (batchID, billID string) {
	t.Helper()
	po := r.placedOrder(t)
	grn := r.postReceipt(t, r.receipt(po, 60, 6, 0), "pending")
	r.waitStatus(t, "/goods-receipts/"+grn, "received")
	batchID, _, _ = r.batchOf(t, grn)
	total := int64(210000)
	st, out := r.post(t, "/bills", purchaseports.BillRequest{SupplierID: r.supplierID, InvoiceNo: "INV/0042", BillDate: purchaseToday(),
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}})
	if st != http.StatusCreated {
		t.Fatalf("post bill: %d %v", st, out)
	}
	billID, _ = out["id"].(string)
	if mv := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"}); mv.status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.status, mv.body)
	}
	return batchID, billID
}

func (r purchaseRig) expiredNote(batchID, billID string) purchaseports.DebitNoteRequest {
	return purchaseports.DebitNoteRequest{SupplierID: r.supplierID, BillID: billID, Reason: "expired",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: r.productID, BatchID: batchID, Qty: 10}}}
}

func TestE2E_DebitNoteSaga_IssuedSendsTheGoodsBack(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	batchID, billID := r.billedBatch(t)

	st, out := r.post(t, "/debit-notes", r.expiredNote(batchID, billID))
	if st != http.StatusCreated || out["status"] != "pending" || out["number"] != "DN-0001" {
		t.Fatalf("debit note: %d %v, want 201 pending DN-0001", st, out)
	}
	note, _ := out["id"].(string)
	// a pending note already lowers the bill: 10 x 50.00 + 5% = 525.00
	doc := r.waitStatus(t, "/debit-notes/"+note, "issued")
	if doc["failure"] != nil {
		t.Fatalf("an issued note has no failure: %v", doc)
	}
	if onHand, q := r.batchStock(t, batchID); onHand != 56 || q != 0 {
		t.Fatalf("after the return: on hand %d quarantined %d, want 56 and 0", onHand, q)
	}
	if got := r.get(t, "/bills/"+billID)["outstanding_paise"].(float64); got != 210000-52500 {
		t.Fatalf("outstanding %v, want %d", got, 210000-52500)
	}
	// attack: free stock cannot go back: the pre-check answers at once, nothing is saved
	if st, out = r.post(t, "/debit-notes", r.expiredNote(batchID, billID)); st != http.StatusConflict || codeOf(out) != "not_quarantined" {
		t.Fatalf("return of free stock: %d %v, want 409 not_quarantined", st, out)
	}
	if n := r.requestsOf(t, note); n != 1 {
		t.Fatalf("Inventory decided %d requests for the note, want 1", n)
	}
}

func TestE2E_DebitNoteSaga_RefusalFailsTheNoteAndRestoresTheBill(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	batchID, billID := r.billedBatch(t)

	// the units are released from quarantine after the note passed the pre-check and before Inventory answers
	stack.pause()
	st, out := r.post(t, "/debit-notes", r.expiredNote(batchID, billID))
	if st != http.StatusCreated || out["status"] != "pending" {
		t.Fatalf("debit note: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	if got := r.get(t, "/bills/"+billID)["outstanding_paise"].(float64); got != 210000-52500 {
		t.Fatalf("a pending note lowers the bill: outstanding %v", got)
	}
	if mv := r.f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.tok,
		invports.LogMovementRequest{Type: "release_quarantine", Quantity: 10, Reason: "checked again"}); mv.status != http.StatusCreated {
		t.Fatalf("release quarantine: %d %s", mv.status, mv.body)
	}
	stack.resume()

	doc := r.waitStatus(t, "/debit-notes/"+note, "failed")
	f, _ := doc["failure"].(map[string]any)
	if f["code"] != "not_quarantined" || f["batch_id"] != batchID {
		t.Fatalf("failure %v, want not_quarantined on the batch", f)
	}
	if doc["number"] != "DN-0001" {
		t.Fatalf("a failed note keeps its number: %v", doc["number"])
	}
	bill := r.get(t, "/bills/"+billID)
	if bill["outstanding_paise"].(float64) != 210000 || bill["debited_paise"].(float64) != 0 {
		t.Fatalf("the bill is not restored: %v", bill)
	}
	// a failed note takes no credit-note number
	if st, out = r.post(t, "/debit-notes/"+note+"/credit-notes", purchaseports.CreditNoteRequest{SupplierCreditRef: "CN/1"}); st != http.StatusConflict || codeOf(out) != "debit_note_failed" {
		t.Fatalf("credit note on a failed note: %d %v, want 409 debit_note_failed", st, out)
	}
	// and the statement counts neither the note nor its effect
	led, _ := r.get(t, "/suppliers/"+r.supplierID+"/ledger-entries")["items"].([]any)
	if len(led) != 1 {
		t.Fatalf("statement has %d rows, want 1 (the bill): %v", len(led), led)
	}
}

func TestE2E_DebitNoteSaga_AShortNoteIsIssuedAtOnce(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	_, billID := r.billedBatch(t)

	st, out := r.post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.supplierID, BillID: billID, Reason: "short",
		Lines: []purchaseports.DebitNoteLineRequest{{Description: "short supply", BillLineNo: 1, Qty: 2}}})
	if st != http.StatusCreated || out["status"] != "issued" {
		t.Fatalf("short note: %d %v, want 201 issued", st, out)
	}
	note, _ := out["id"].(string)
	if n := r.requestsOf(t, note); n != 0 {
		t.Fatalf("Inventory was asked %d times for a note with no stock lines", n)
	}
}

func TestE2E_PurchaseSaga_AStalledDocumentIsSentAgain(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	po := r.placedOrder(t)

	stack.pause()
	grn := r.postReceipt(t, r.receipt(po, 60, 6, 0), "pending")
	if got := r.get(t, "/goods-receipts/"+grn)["stalled"]; got != false {
		t.Fatalf("a fresh pending receipt is stalled: %v", got)
	}
	ageRequest(t, r.f.Pool, "goods_receipts", grn, 6*time.Minute)
	if got := r.get(t, "/goods-receipts/"+grn)["stalled"]; got != true {
		t.Fatalf("a receipt pending for six minutes is not stalled: %v", got)
	}
	if items, _ := r.get(t, "/goods-receipts")["items"].([]any); len(items) != 1 || items[0].(map[string]any)["stalled"] != true {
		t.Fatalf("the list does not mark the stalled receipt: %v", items)
	}
	// Try again restarts the clock and sends the request again; with the bus back the receipt settles
	st, out := r.post(t, "/goods-receipts/"+grn+"/retry", nil)
	if st != http.StatusOK || out["stalled"] != false {
		t.Fatalf("retry: %d %v, want 200 with the clock restarted", st, out)
	}
	stack.resume()
	r.waitStatus(t, "/goods-receipts/"+grn, "received")
	if _, onHand, _ := r.batchOf(t, grn); onHand != 66 {
		t.Fatalf("on hand %d, want 66", onHand)
	}

	// the same for a note
	batchID, billID := r.billedBatch(t)
	stack.pause()
	st, out = r.post(t, "/debit-notes", r.expiredNote(batchID, billID))
	if st != http.StatusCreated {
		t.Fatalf("debit note: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	ageRequest(t, r.f.Pool, "debit_notes", note, 6*time.Minute)
	if got := r.get(t, "/debit-notes/"+note)["stalled"]; got != true {
		t.Fatalf("a note pending for six minutes is not stalled: %v", got)
	}
	if st, out = r.post(t, "/debit-notes/"+note+"/retry", nil); st != http.StatusOK || out["stalled"] != false {
		t.Fatalf("note retry: %d %v", st, out)
	}
	stack.resume()
	r.waitStatus(t, "/debit-notes/"+note, "issued")
}

// C-1: a failed receipt releases the delivery it booked: once the cause is fixed the same delivery is posted
// again and goes through, instead of answering 409 duplicate_receipt naming the failed receipt. Two receipts of one
// new batch with different expiries wait in the outbox; Inventory takes the first and refuses the second.
func TestE2E_GoodsReceiptSaga_AFailedReceiptReleasesItsDelivery(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	stack := startPurchaseSagaStack(t, r.f.Pool)
	po := r.placedOrder(t)

	stack.pause()
	a, b := r.receipt(po, 30, 0, 0), r.receipt(po, 30, 0, 0)
	a.SupplierRef, b.SupplierRef = "CH-A", "CH-B"
	b.Lines[0].ExpiryDate = expiry.MonthEnd(purchaseDay().Year()+3, 1).Format(time.DateOnly)
	idA, idB := r.postReceipt(t, a, "pending"), r.postReceipt(t, b, "pending")
	if st, out := r.post(t, "/goods-receipts", b); st != http.StatusConflict || codeOf(out) != "duplicate_receipt" {
		t.Fatalf("same delivery while pending: %d %v, want 409 duplicate_receipt", st, out)
	}
	stack.resume()
	waitFor(t, "both receipts settled", func() bool {
		return r.get(t, "/goods-receipts/"+idA)["status"] != "pending" && r.get(t, "/goods-receipts/"+idB)["status"] != "pending"
	})
	won, lost, wonReq, lostReq := idA, idB, a, b
	if r.get(t, "/goods-receipts/"+idA)["status"] == "failed" {
		won, lost, wonReq, lostReq = idB, idA, b, a
	}
	if r.get(t, "/goods-receipts/"+won)["status"] != "received" || r.get(t, "/goods-receipts/"+lost)["status"] != "failed" {
		t.Fatal("want one receipt received and the other failed")
	}

	// the cause is fixed (the printed expiry is corrected); the same delivery goes through
	lostReq.Lines[0].ExpiryDate = wonReq.Lines[0].ExpiryDate
	again := r.postReceipt(t, lostReq, "pending")
	if again == lost {
		t.Fatal("the new receipt is the failed one")
	}
	r.waitStatus(t, "/goods-receipts/"+again, "received")
	if _, onHand, _ := r.batchOf(t, again); onHand != 60 {
		t.Fatalf("on hand %d, want 60 (both deliveries in the one batch)", onHand)
	}
	if got := r.get(t, "/goods-receipts/"+lost)["status"]; got != "failed" {
		t.Fatalf("the failed receipt changed to %v", got)
	}
}
