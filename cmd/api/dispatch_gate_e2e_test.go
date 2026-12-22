//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(), and
// every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers
// against a real Postgres; virtual time cannot model that.
//
// arch-test:raw-sql-reason — the proof ages a batch past its printed month (no API moves a
// batch expiry) and reads dispatch rows (a different module's table) as the company.

// Review G2e E1 and E2: the dispatch gate judges the order, not only its invoice. An order
// that was invoiced while its batch was valid still must not ship once the printed month has
// ended with the goods in the warehouse; a cancelled order keeps its invoice and must not
// ship either. The normal path is not slowed: invoiced, valid, dispatched, in transit,
// delivered.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/dispatchtest"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_Dispatch_TheGateJudgesTheOrderAndItsGoods(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "dispgate")
	tok := reg.AccessToken
	startFulfilmentStack(t, f.Pool)
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	// flow runs the production fulfilment of one order to the point where the goods are
	// still in the warehouse: reserved, packed, invoiced, its consignment note pending.
	flow := func(sku string) (batchID, noteID string) {
		t.Helper()
		productID := invCreateProduct(t, f, tok, sku, nil)
		now := time.Now().UTC()
		add := invAddBatch(t, f, tok, productID, "LOT-"+sku, expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
		if add.status != http.StatusCreated {
			t.Fatalf("add batch: %d %s", add.status, add.body)
		}
		batchID, _ = invObj(t, add.body)["batch_id"].(string)
		orderID, orderPath := confirmedOrderOn(t, f, tok, productID, sku)
		waitFor(t, "the confirmed order reserves 10 units", func() bool {
			b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
			r, _ := b["quantity_reserved"].(float64)
			return r == 10
		})
		ensureStockHeld(t, f, tok, orderPath)
		if r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.status != http.StatusOK {
			t.Fatalf("pack: %d %s", r.status, r.body)
		}
		orderState := func() string {
			var ord ordersports.OrderDto
			if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, orderPath, tok, nil).body, &ord); err != nil {
				return ""
			}
			return ord.State
		}
		waitFor(t, "the order is invoiced", func() bool { return orderState() == "invoiced" })
		waitFor(t, "the consignment note exists", func() bool {
			found := false
			inCompany(func(tx pgx.Tx) error {
				note, ok, err := dispatchtest.NoteOfOrder(t.Context(), tx, orderID)
				found = ok && err == nil
				if found {
					noteID = pgconv.UUIDFromPg(note.ID).String()
				}
				return nil
			})
			return found
		})
		return batchID, noteID
	}
	notePath := func(id string) string { return "/api/v1/dispatch/consignment-notes/" + id }
	noteStatus := func(id string) string {
		var n dispatchports.ConsignmentNoteDto
		if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, notePath(id), tok, nil).body, &n); err != nil {
			t.Fatalf("decode note: %v", err)
		}
		return n.Status
	}

	t.Run("invoiced and valid: dispatched, in transit, delivered", func(t *testing.T) {
		// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
		batchID, noteID := flow("GATE-OK")
		stock := func() (onHand, reserved float64) {
			b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
			onHand, _ = b["quantity_on_hand"].(float64)
			reserved, _ = b["quantity_reserved"].(float64)
			return onHand, reserved
		}
		if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
			t.Fatalf("before the dispatch: on hand %v reserved %v; want 20 and 10 (the pack deducts nothing)", onHand, reserved)
		}
		if r := f.authedJSON(t, http.MethodPost, notePath(noteID)+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-1"}); r.status != http.StatusOK {
			t.Fatalf("dispatch: %d %s; want 200", r.status, r.body)
		}
		waitFor(t, "the saga dispatches the note", func() bool { return noteStatus(noteID) == "dispatched" })
		if onHand, reserved := stock(); onHand != 10 || reserved != 0 {
			t.Fatalf("after the dispatch: on hand %v reserved %v; want 10 and 0", onHand, reserved)
		}
		if r := f.authedJSON(t, http.MethodPost, notePath(noteID)+"/in-transit", tok, nil); r.status != http.StatusOK {
			t.Fatalf("in transit: %d %s; want 200", r.status, r.body)
		}
		if r := f.authedJSON(t, http.MethodPost, notePath(noteID)+"/delivered", tok, nil); r.status != http.StatusOK {
			t.Fatalf("delivered: %d %s; want 200", r.status, r.body)
		}
	})

	t.Run("invoiced while valid, the month ends with the goods in the warehouse: the note fails", func(t *testing.T) {
		// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
		batchID, noteID := flow("GATE-EXP")
		now := time.Now().UTC()
		inCompany(func(tx pgx.Tx) error {
			return inventorytest.SetBatchExpiry(t.Context(), tx, batchID, expiry.MonthEnd(now.Year(), now.Month()-1))
		})
		r := f.authedJSON(t, http.MethodPost, notePath(noteID)+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-2"})
		if r.status != http.StatusOK {
			t.Fatalf("dispatch after the month ended: %d %s; want 200 (the refusal is the saga's answer)", r.status, r.body)
		}
		waitFor(t, "the saga fails the note", func() bool { return noteStatus(noteID) == "dispatch_failed" })
		var n dispatchports.ConsignmentNoteDto
		if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, notePath(noteID), tok, nil).body, &n); err != nil {
			t.Fatalf("decode note: %v", err)
		}
		if n.DispatchFailure == nil || n.DispatchFailure.Code != "order_stock_expired" {
			t.Fatalf("failure %+v; want order_stock_expired", n.DispatchFailure)
		}
	})
}

func TestE2E_Dispatch_ACancelledOrderKeepsItsInvoiceButIsNeverShipped(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "dispcancel").AccessToken
	orderID := invoicedOrderID(t, f, tok, "GATE-CANCEL")
	orderPath := "/api/v1/orders/orders/" + orderID
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.status, r.body)
	}
	mk := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if mk.status != http.StatusCreated {
		t.Fatalf("note: %d %s", mk.status, mk.body)
	}
	noteID, _ := invObj(t, mk.body)["consignment_note_id"].(string)
	// The cancel's event races the note's creation and the dispatch: the note ends `failed` with the order (the
	// event won), or `dispatch_failed` with order_not_dispatchable (Orders refused first). It is never shipped.
	r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+noteID+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-3"})
	if r.status != http.StatusOK && r.status != http.StatusConflict {
		t.Fatalf("dispatch on a cancelled order: %d %s; want 200 (the saga answers) or 409 (the note was failed with the order)", r.status, r.body)
	}
	waitFor(t, "the note ends without shipping", func() bool {
		var n dispatchports.ConsignmentNoteDto
		if json.Unmarshal(f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+noteID, tok, nil).body, &n) != nil {
			return false
		}
		switch n.Status {
		case "failed":
			return true
		case "dispatch_failed":
			if n.DispatchFailure == nil || n.DispatchFailure.Code != "order_not_dispatchable" {
				t.Fatalf("failure %+v; want order_not_dispatchable", n.DispatchFailure)
			}
			return true
		}
		return false
	})
	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, orderPath, tok, nil).body, &ord); err != nil || ord.State != "cancelled" {
		t.Fatalf("the order is %q (%v); want cancelled, never dispatched", ord.State, err)
	}
}
