//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
// Postgres; virtual time cannot model that.

// The receipt and return sagas of Purchase end to end (design X4E §3, §4, §6): a goods receipt and a debit note
// that returns goods are saved Pending, Inventory answers by event on the production outbox, forwarder and
// router, and the document ends Received / Issued or Failed with its reason.

package host_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// *pgxpool.Pool -> *purchaseSagaStack

// ageRequest moves a document's request time back, as if Inventory had not answered for that long.
func ageRequest(t *testing.T, pool *pgxpool.Pool, table, id string, by time.Duration) {
	t.Helper()
	dsn, _ := hosttest.OwnerDSNs.Load(pool)
	conn, err := pgx.Connect(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if _, err := conn.Exec(t.Context(), `UPDATE purchase.`+table+` SET requested_at = requested_at - make_interval(secs => $2) WHERE id = $1`, id, by.Seconds()); err != nil {
		t.Fatalf("age the request: %v", err)
	}
}

func TestHTTP_GoodsReceiptSaga_ReceivedTakesStockIn(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	po := r.PlacedOrder(t)

	// a batch printed to expire this month (the default stop) is received with Inventory's warning, never refused
	req := r.Receipt(po, 60, 6, 3)
	req.Lines[0].ExpiryDate = expiry.MonthEnd(hosttest.PurchaseDay().Year(), hosttest.PurchaseDay().Month()).Format(time.DateOnly)
	st, ans := r.Post(t, "/goods-receipts", req)
	if st != http.StatusCreated || ans["status"] != "pending" {
		t.Fatalf("post receipt: %d %v, want 201 pending", st, ans)
	}
	if w, _ := ans["warnings"].([]any); len(w) != 1 || w[0] != "past_sellable_cutoff" {
		t.Fatalf("warnings %v, want [past_sellable_cutoff] (the judge answered before the post)", ans["warnings"])
	}
	grn, _ := ans["id"].(string)
	doc := r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	if doc["stalled"] != false || doc["failure"] != nil {
		t.Fatalf("a received receipt is neither stalled nor failed: %v", doc)
	}
	_, onHand, _ := r.BatchOf(t, grn)
	if onHand != 66 {
		t.Fatalf("batch on hand %d, want 66 (60 accepted + 6 free)", onHand)
	}
	if got := r.Get(t, "/orders/"+po)["state"]; got != "part_received" {
		t.Fatalf("order state %v, want part_received", got)
	}
	if n := r.RequestsOf(t, grn); n != 1 {
		t.Fatalf("Inventory decided %d requests for the receipt, want 1", n)
	}
}

func TestHTTP_GoodsReceiptSaga_InventoryRefusalFailsTheReceiptAndReversesTheOrder(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	stack := hosttest.StartPurchaseSagaStack(t, r.F.Pool)
	po := r.PlacedOrder(t)

	// the request waits in the outbox while the product goes inactive: Inventory refuses what the judge accepted
	stack.Pause()
	grn := r.PostReceipt(t, r.Receipt(po, 60, 0, 0), "pending")
	if got := r.Get(t, "/orders/"+po)["state"]; got != "part_received" {
		t.Fatalf("a pending receipt holds its quantities on the order: state %v", got)
	}
	if d := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+r.ProductID+"/deactivate", r.Tok, nil); d.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", d.Status, d.Body)
	}
	stack.Resume()

	doc := r.WaitStatus(t, "/goods-receipts/"+grn, "failed")
	f, _ := doc["failure"].(map[string]any)
	if f["code"] != "product_inactive" || f["line_no"] != float64(1) || f["failed_at"] == nil {
		t.Fatalf("failure %v, want product_inactive on line 1", f)
	}
	if doc["number"] != "GRN-0001" {
		t.Fatalf("a failed receipt keeps its number: %v", doc["number"])
	}
	if got := r.Get(t, "/orders/"+po)["state"]; got != "placed" {
		t.Fatalf("order state %v, want placed again (the received quantities are released)", got)
	}
	// the refusal left nothing in Inventory: no batch, no movement
	if n := r.InventoryCount(t, func(tx pgx.Tx) (int, error) {
		return inventorytest.CountBatchesOfProduct(t.Context(), tx, r.ProductID)
	}); n != 0 {
		t.Fatalf("a refused receipt left %d batches", n)
	}
	if n := r.InventoryCount(t, func(tx pgx.Tx) (int, error) {
		return inventorytest.CountMovementsOfProduct(t.Context(), tx, tenancy.ID(r.Reg.TenantID), r.ProductID)
	}); n != 0 {
		t.Fatalf("a refused receipt left %d stock movements", n)
	}
	// a failed receipt is final: it is never billable and never in the to-bill list
	if items, _ := r.Get(t, "/goods-receipts?to_bill=true")["items"].([]any); len(items) != 0 {
		t.Fatalf("a failed receipt is listed to bill: %v", items)
	}
}

func TestHTTP_GoodsReceiptSaga_APendingReceiptIsNotBillable(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	stack := hosttest.StartPurchaseSagaStack(t, r.F.Pool)
	po := r.PlacedOrder(t)

	stack.Pause()
	grn := r.PostReceipt(t, r.Receipt(po, 40, 0, 0), "pending")
	total := int64(210000)
	bill := purchaseports.BillRequest{SupplierID: r.SupplierID, InvoiceNo: "INV/9001", BillDate: hosttest.PurchaseToday(),
		InvoiceTotalPaise: &total, Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40}}}
	if st, out := r.Post(t, "/bills", bill); st != http.StatusConflict || hosttest.CodeOf(out) != "receipt_not_received" {
		t.Fatalf("bill on a pending receipt: %d %v, want 409 receipt_not_received", st, out)
	}
	if items, _ := r.Get(t, "/goods-receipts?to_bill=true")["items"].([]any); len(items) != 0 {
		t.Fatalf("a pending receipt is listed to bill: %v", items)
	}
	stack.Resume()
	r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	if items, _ := r.Get(t, "/goods-receipts?to_bill=true")["items"].([]any); len(items) != 1 {
		t.Fatalf("a received receipt is listed to bill: %v", items)
	}
}

func TestHTTP_GoodsReceiptSaga_AMaterialOnlyReceiptIsReceivedAtOnce(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	st, mat := r.Post(t, "/materials", purchaseports.MaterialRequest{Name: hosttest.Ptr("Carton 10x10"), Unit: hosttest.Ptr("nos"), HSN: hosttest.Ptr("4819"), GSTRateBps: hosttest.IntPtr(1800)})
	if st != http.StatusCreated {
		t.Fatalf("create material: %d %v", st, mat)
	}
	materialID, _ := mat["id"].(string)
	req := purchaseports.GoodsReceiptRequest{SupplierID: r.SupplierID, SupplierRef: "CH-M1", ReceivedOn: hosttest.PurchaseToday(),
		Lines: []purchaseports.ReceiptLineRequest{{Kind: "material", ItemID: materialID, ReceivedQty: 300, RatePaise: 200}}}
	// no medicine line takes units: nothing to ask Inventory, so the receipt is received in the same answer
	grn := r.PostReceipt(t, req, "received")
	if got := r.Get(t, "/goods-receipts/"+grn)["status"]; got != "received" {
		t.Fatalf("status %v, want received", got)
	}
	if got := r.Get(t, "/materials/"+materialID)["quantity_on_hand"]; got != float64(300) {
		t.Fatalf("material on hand %v, want 300 at once", got)
	}
	if n := r.RequestsOf(t, grn); n != 0 {
		t.Fatalf("Inventory was asked %d times for a receipt that takes no units", n)
	}
}

// X4E-5 ruling (carried review item): a product line whose every unit is rejected takes no units, so it is not
// judged and creates no batch (never an already-expired zero-unit batch); a receipt of such lines is received at once.
func TestHTTP_GoodsReceiptSaga_AllRejectedCreatesNoBatchAndIsReceivedAtOnce(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	po := r.PlacedOrder(t)
	req := r.Receipt(po, 0, 0, 12)
	req.SupplierRef = "CH-ZERO"
	grn := r.PostReceipt(t, req, "received")
	lines, _ := r.Get(t, "/goods-receipts/"+grn)["lines"].([]any)
	if id, _ := lines[0].(map[string]any)["batch_id"].(string); id != "" {
		t.Fatalf("an all-rejected line has batch %q, want none", id)
	}
	if n := r.RequestsOf(t, grn); n != 0 {
		t.Fatalf("Inventory was asked %d times for a line that takes no units", n)
	}
	if got := r.Get(t, "/goods-receipts/"+grn)["billing"]; got != "nothing_to_bill" {
		t.Fatalf("billing %v, want nothing_to_bill", got)
	}
}

func TestHTTP_GoodsReceiptSaga_LineRefusalsStayImmediate(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	po := r.PlacedOrder(t)

	future := r.Receipt(po, 5, 0, 0)
	future.Lines[0].MfgDate = hosttest.PurchaseDay().AddDate(0, 1, 0).Format(time.DateOnly)
	if st, out := r.Post(t, "/goods-receipts", future); st != http.StatusUnprocessableEntity || hosttest.CodeOf(out) != "invalid_batch" {
		t.Fatalf("future manufacture date: %d %v, want an immediate 422 invalid_batch", st, out)
	}
	if items, _ := r.Get(t, "/goods-receipts")["items"].([]any); len(items) != 0 {
		t.Fatalf("a refused line left a receipt behind: %v", items)
	}
	if got := r.Get(t, "/orders/"+po)["state"]; got != "placed" {
		t.Fatalf("a refused line moved the order to %v", got)
	}
}

func TestHTTP_GoodsReceiptSaga_RedeliveredRequestReceivesOnce(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	stack := hosttest.StartPurchaseSagaStack(t, r.F.Pool)
	po := r.PlacedOrder(t)

	// the request sits in the outbox; "Try again" sends it a second time before the first is delivered
	stack.Pause()
	grn := r.PostReceipt(t, r.Receipt(po, 60, 6, 0), "pending")
	if st, out := r.Post(t, "/goods-receipts/"+grn+"/retry", nil); st != http.StatusOK || out["status"] != "pending" {
		t.Fatalf("retry: %d %v, want 200 with the pending receipt", st, out)
	}
	stack.Resume()

	r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	_, onHand, _ := r.BatchOf(t, grn)
	if onHand != 66 {
		t.Fatalf("batch on hand %d after two deliveries, want 66 (received once)", onHand)
	}
	if n := r.RequestsOf(t, grn); n != 1 {
		t.Fatalf("Inventory decided %d requests, want 1", n)
	}
	// a receipt that is no longer pending cannot be retried
	if st, out := r.Post(t, "/goods-receipts/"+grn+"/retry", nil); st != http.StatusConflict || hosttest.CodeOf(out) != "not_pending" {
		t.Fatalf("retry of a received receipt: %d %v, want 409 not_pending", st, out)
	}
}

func TestHTTP_DebitNoteSaga_IssuedSendsTheGoodsBack(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	batchID, billID := r.BilledBatch(t)

	st, out := r.Post(t, "/debit-notes", r.ExpiredNote(batchID, billID))
	if st != http.StatusCreated || out["status"] != "pending" || out["number"] != "DN-0001" {
		t.Fatalf("debit note: %d %v, want 201 pending DN-0001", st, out)
	}
	note, _ := out["id"].(string)
	// a pending note already lowers the bill: 10 x 50.00 + 5% = 525.00
	doc := r.WaitStatus(t, "/debit-notes/"+note, "issued")
	if doc["failure"] != nil {
		t.Fatalf("an issued note has no failure: %v", doc)
	}
	if onHand, q := r.BatchStock(t, batchID); onHand != 56 || q != 0 {
		t.Fatalf("after the return: on hand %d quarantined %d, want 56 and 0", onHand, q)
	}
	if got := r.Get(t, "/bills/"+billID)["outstanding_paise"].(float64); got != 210000-52500 {
		t.Fatalf("outstanding %v, want %d", got, 210000-52500)
	}
	// attack: free stock cannot go back: the pre-check answers at once, nothing is saved
	if st, out = r.Post(t, "/debit-notes", r.ExpiredNote(batchID, billID)); st != http.StatusConflict || hosttest.CodeOf(out) != "not_quarantined" {
		t.Fatalf("return of free stock: %d %v, want 409 not_quarantined", st, out)
	}
	if n := r.RequestsOf(t, note); n != 1 {
		t.Fatalf("Inventory decided %d requests for the note, want 1", n)
	}
}

func TestHTTP_DebitNoteSaga_RefusalFailsTheNoteAndRestoresTheBill(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	stack := hosttest.StartPurchaseSagaStack(t, r.F.Pool)
	batchID, billID := r.BilledBatch(t)

	// the units are released from quarantine after the note passed the pre-check and before Inventory answers
	stack.Pause()
	st, out := r.Post(t, "/debit-notes", r.ExpiredNote(batchID, billID))
	if st != http.StatusCreated || out["status"] != "pending" {
		t.Fatalf("debit note: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	if got := r.Get(t, "/bills/"+billID)["outstanding_paise"].(float64); got != 210000-52500 {
		t.Fatalf("a pending note lowers the bill: outstanding %v", got)
	}
	if mv := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.Tok,
		invports.LogMovementRequest{Type: "release_quarantine", Quantity: 10, Reason: "checked again"}); mv.Status != http.StatusCreated {
		t.Fatalf("release quarantine: %d %s", mv.Status, mv.Body)
	}
	stack.Resume()

	doc := r.WaitStatus(t, "/debit-notes/"+note, "failed")
	f, _ := doc["failure"].(map[string]any)
	if f["code"] != "not_quarantined" || f["batch_id"] != batchID {
		t.Fatalf("failure %v, want not_quarantined on the batch", f)
	}
	if doc["number"] != "DN-0001" {
		t.Fatalf("a failed note keeps its number: %v", doc["number"])
	}
	bill := r.Get(t, "/bills/"+billID)
	if bill["outstanding_paise"].(float64) != 210000 || bill["debited_paise"].(float64) != 0 {
		t.Fatalf("the bill is not restored: %v", bill)
	}
	// a failed note takes no credit-note number
	if st, out = r.Post(t, "/debit-notes/"+note+"/credit-notes", purchaseports.CreditNoteRequest{SupplierCreditRef: "CN/1"}); st != http.StatusConflict || hosttest.CodeOf(out) != "debit_note_failed" {
		t.Fatalf("credit note on a failed note: %d %v, want 409 debit_note_failed", st, out)
	}
	// and the statement counts neither the note nor its effect
	led, _ := r.Get(t, "/suppliers/"+r.SupplierID+"/ledger-entries")["items"].([]any)
	if len(led) != 1 {
		t.Fatalf("statement has %d rows, want 1 (the bill): %v", len(led), led)
	}
}

func TestHTTP_DebitNoteSaga_AShortNoteIsIssuedAtOnce(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, billID := r.BilledBatch(t)

	st, out := r.Post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, BillID: billID, Reason: "short",
		Lines: []purchaseports.DebitNoteLineRequest{{Description: "short supply", BillLineNo: 1, Qty: 2}}})
	if st != http.StatusCreated || out["status"] != "issued" {
		t.Fatalf("short note: %d %v, want 201 issued", st, out)
	}
	note, _ := out["id"].(string)
	if n := r.RequestsOf(t, note); n != 0 {
		t.Fatalf("Inventory was asked %d times for a note with no stock lines", n)
	}
}

func TestHTTP_PurchaseSaga_AStalledDocumentIsSentAgain(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	stack := hosttest.StartPurchaseSagaStack(t, r.F.Pool)
	po := r.PlacedOrder(t)

	stack.Pause()
	grn := r.PostReceipt(t, r.Receipt(po, 60, 6, 0), "pending")
	if got := r.Get(t, "/goods-receipts/"+grn)["stalled"]; got != false {
		t.Fatalf("a fresh pending receipt is stalled: %v", got)
	}
	ageRequest(t, r.F.Pool, "goods_receipts", grn, 6*time.Minute)
	if got := r.Get(t, "/goods-receipts/"+grn)["stalled"]; got != true {
		t.Fatalf("a receipt pending for six minutes is not stalled: %v", got)
	}
	if items, _ := r.Get(t, "/goods-receipts")["items"].([]any); len(items) != 1 || items[0].(map[string]any)["stalled"] != true {
		t.Fatalf("the list does not mark the stalled receipt: %v", items)
	}
	// Try again restarts the clock and sends the request again; with the bus back the receipt settles
	st, out := r.Post(t, "/goods-receipts/"+grn+"/retry", nil)
	if st != http.StatusOK || out["stalled"] != false {
		t.Fatalf("retry: %d %v, want 200 with the clock restarted", st, out)
	}
	stack.Resume()
	r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	if _, onHand, _ := r.BatchOf(t, grn); onHand != 66 {
		t.Fatalf("on hand %d, want 66", onHand)
	}

	// the same for a note
	batchID, billID := r.BilledBatch(t)
	stack.Pause()
	st, out = r.Post(t, "/debit-notes", r.ExpiredNote(batchID, billID))
	if st != http.StatusCreated {
		t.Fatalf("debit note: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	ageRequest(t, r.F.Pool, "debit_notes", note, 6*time.Minute)
	if got := r.Get(t, "/debit-notes/"+note)["stalled"]; got != true {
		t.Fatalf("a note pending for six minutes is not stalled: %v", got)
	}
	if st, out = r.Post(t, "/debit-notes/"+note+"/retry", nil); st != http.StatusOK || out["stalled"] != false {
		t.Fatalf("note retry: %d %v", st, out)
	}
	stack.Resume()
	r.WaitStatus(t, "/debit-notes/"+note, "issued")
}

// C-1: a failed receipt releases the delivery it booked: once the cause is fixed the same delivery is posted
// again and goes through, instead of answering 409 duplicate_receipt naming the failed receipt. Two receipts of one
// new batch with different expiries wait in the outbox; Inventory takes the first and refuses the second.
func TestHTTP_GoodsReceiptSaga_AFailedReceiptReleasesItsDelivery(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	stack := hosttest.StartPurchaseSagaStack(t, r.F.Pool)
	po := r.PlacedOrder(t)

	stack.Pause()
	a, b := r.Receipt(po, 30, 0, 0), r.Receipt(po, 30, 0, 0)
	a.SupplierRef, b.SupplierRef = "CH-A", "CH-B"
	b.Lines[0].ExpiryDate = expiry.MonthEnd(hosttest.PurchaseDay().Year()+3, 1).Format(time.DateOnly)
	idA, idB := r.PostReceipt(t, a, "pending"), r.PostReceipt(t, b, "pending")
	if st, out := r.Post(t, "/goods-receipts", b); st != http.StatusConflict || hosttest.CodeOf(out) != "duplicate_receipt" {
		t.Fatalf("same delivery while pending: %d %v, want 409 duplicate_receipt", st, out)
	}
	stack.Resume()
	hosttest.WaitFor(t, "both receipts settled", func() bool {
		return r.Get(t, "/goods-receipts/"+idA)["status"] != "pending" && r.Get(t, "/goods-receipts/"+idB)["status"] != "pending"
	})
	won, lost, wonReq, lostReq := idA, idB, a, b
	if r.Get(t, "/goods-receipts/"+idA)["status"] == "failed" {
		won, lost, wonReq, lostReq = idB, idA, b, a
	}
	if r.Get(t, "/goods-receipts/"+won)["status"] != "received" || r.Get(t, "/goods-receipts/"+lost)["status"] != "failed" {
		t.Fatal("want one receipt received and the other failed")
	}

	// the cause is fixed (the printed expiry is corrected); the same delivery goes through
	lostReq.Lines[0].ExpiryDate = wonReq.Lines[0].ExpiryDate
	again := r.PostReceipt(t, lostReq, "pending")
	if again == lost {
		t.Fatal("the new receipt is the failed one")
	}
	r.WaitStatus(t, "/goods-receipts/"+again, "received")
	if _, onHand, _ := r.BatchOf(t, again); onHand != 60 {
		t.Fatalf("on hand %d, want 60 (both deliveries in the one batch)", onHand)
	}
	if got := r.Get(t, "/goods-receipts/"+lost)["status"]; got != "failed" {
		t.Fatalf("the failed receipt changed to %v", got)
	}
}

// PBI-23: after stock was moved off a wrong batch, a debit note names the new batch and is stamped from the
// receipt line the units came in on.
func TestHTTP_DebitNoteSaga_ReturnsRebatchedStock(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	wrong, billID := r.BilledBatch(t)
	move := func(batchID string, body map[string]any) {
		t.Helper()
		if x := hosttest.InvMoveBody(t, r.F, r.Tok, batchID, body); x.Status != http.StatusCreated && x.Status != http.StatusOK {
			t.Fatalf("%v: %d %s", body["type"], x.Status, x.Body)
		}
	}
	added := hosttest.InvAddBatch(t, r.F, r.Tok, r.ProductID, "LOT-RIGHT", hosttest.PurchaseDay().AddDate(1, 0, 0), nil)
	if added.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", added.Status, added.Body)
	}
	right, _ := hosttest.InvObj(t, added.Body)["batch_id"].(string)
	move(wrong, hosttest.InvMovementBody("release_quarantine", 10, "moving batch"))
	rebatch := hosttest.InvMovementBody("rebatch", 66, "wrong batch number at receipt")
	rebatch["target_batch_id"] = right
	move(wrong, rebatch)
	if onHand, _ := r.BatchStock(t, wrong); onHand != 0 {
		t.Fatalf("wrong batch still holds %d", onHand)
	}
	move(right, hosttest.InvMovementBody("quarantine", 10, "expired"))

	st, out := r.Post(t, "/debit-notes", r.ExpiredNote(right, billID))
	if st != http.StatusCreated {
		t.Fatalf("debit note on the new batch: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	r.WaitStatus(t, "/debit-notes/"+note, "issued")
	if onHand, q := r.BatchStock(t, right); onHand != 56 || q != 0 {
		t.Fatalf("after the return: on hand %d quarantined %d, want 56 and 0", onHand, q)
	}
}
