//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the fixtures bound their own start.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// PBI-20: goods come back by invoice line, batch and condition, into stock once, and never more than shipped.
func TestHTTP_CreditNoteReturns_TakeGoodsBackWithinWhatShipped(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "returns")
	o, _, batchID := r.OneLine(t, "RET-1", 20)
	mint := func(returns ...ordersports.CreditNoteReturnDto) hosttest.HttpResp {
		return r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/credit-notes", r.Tok, ordersports.MintCreditNoteRequest{
			Reason: "returned", Lines: []ordersports.MintCreditNoteLineRequest{{Line: 0, Returns: returns}},
		})
	}
	back := func(qty int64, condition string) ordersports.CreditNoteReturnDto {
		return ordersports.CreditNoteReturnDto{BatchID: batchID, Qty: qty, Condition: condition}
	}

	if x := mint(back(1, "saleable")); x.Status != http.StatusConflict || hosttest.ErrorCode(t, x.Body) != "goods_not_dispatched" {
		t.Fatalf("before the dispatch: %d %s, want 409 goods_not_dispatched", x.Status, x.Body)
	}
	r.Dispatched(t, o.NoteID, "DKT-RET-1")
	r.WaitNote(t, o.NoteID, "dispatched")

	x := mint(back(3, "saleable"), back(2, "damaged"))
	r.F.WantStatus(t, "credit note with returns", x, http.StatusCreated)
	// 20 received, 10 shipped, 3 back to the shelf and 2 to quarantine (quarantined units stay on hand)
	movementsOf := func(typ string) (n int) {
		_, movements := hosttest.InvBatchState(t, r.F, r.Tok, batchID)
		for _, m := range movements {
			if m["type"] == typ {
				n++
			}
		}
		return n
	}
	hosttest.WaitFor(t, "the returned goods are taken in", func() bool {
		return movementsOf("customer_return") == 1 && movementsOf("customer_return_quarantine") == 1
	})
	b := r.F.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, r.Tok, nil)
	r.F.WantStatus(t, "GET batch", b, http.StatusOK)
	got := hosttest.InvObj(t, b.Body)
	hosttest.InvWant(t, got, "quantity_on_hand", 15)
	hosttest.InvWant(t, got, "quantity_quarantined", 2)

	// 5 of 10 are left to come back: of two notes of 4 racing, one is refused
	var wg sync.WaitGroup
	res := make([]hosttest.HttpResp, 2)
	for i := range res {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i] = mint(back(4, "saleable"))
		}()
	}
	wg.Wait()
	won, lost := res[0], res[1]
	if won.Status != http.StatusCreated {
		won, lost = lost, won
	}
	if won.Status != http.StatusCreated || lost.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, lost.Body) != "return_exceeds_shipped" {
		t.Fatalf("racing returns = %d %s and %d %s, want one 201 and one 422 return_exceeds_shipped",
			res[0].Status, res[0].Body, res[1].Status, res[1].Body)
	}
}

// PBI-20: goods billed before the books began here are taken back against the opening bill.
func TestHTTP_OpeningBillReturn_IsCappedAtTheBill(t *testing.T) {
	t.Parallel()
	w := newOpeningReceivableWorld(t, "oaret")
	tok := w.owner.AccessToken
	productID := hosttest.InvCreateProduct(t, w.f, tok, "OPEN-RET", nil)
	add := hosttest.InvAddBatch(t, w.f, tok, productID, "OLD-1", hosttest.ValidBatchExpiry(), map[string]any{"initial_quantity": 1})
	w.f.WantStatus(t, "add batch", add, http.StatusCreated)
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)

	// a GST credit note needs the seller's GSTIN
	w.f.WantStatus(t, "company statutory", w.f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+w.owner.TenantID+"/statutory", tok,
		map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F"}), http.StatusOK)
	path := "/api/v1/orders/opening-receivables/" + w.receivableID
	mint := func(unit int64) hosttest.HttpResp {
		return w.f.DoWithHeaders(t, http.MethodPost, path+"/credit-notes", tok, ordersports.MintOpeningCreditNoteRequest{
			Reason: "returned", Lines: []ordersports.MintOpeningCreditNoteLineRequest{{
				ProductID: productID, BatchID: batchID, Qty: 2, Condition: "expired", UnitTaxablePaise: unit,
			}},
		}, w.headers)
	}
	if x := mint(200000); x.Status != http.StatusUnprocessableEntity {
		t.Fatalf("over the bill = %d %s, want 422", x.Status, x.Body)
	}
	w.f.WantStatus(t, "opening credit note", mint(1000), http.StatusCreated)

	got := w.f.DoWithHeaders(t, http.MethodGet, path, tok, nil, w.headers)
	w.f.WantStatus(t, "GET opening receivable", got, http.StatusOK)
	var dto ordersports.OpeningReceivableDto
	if err := json.Unmarshal(got.Body, &dto); err != nil || len(dto.CreditNotes) != 1 {
		t.Fatalf("GET = %s (%v), want its one credit note", got.Body, err)
	}
}
