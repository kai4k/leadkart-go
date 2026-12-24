//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context() and every wait below is
// bounded by waitFor or a fixed settle window.
//
// arch-test:no-synctest — the proofs run the real outbox forwarder and routers against a real
// Postgres; virtual time cannot model that.

// Dispatch is a saga (design X4E §2, ADR 0086, which supersedes ADR 0072): the consignment note asks, Orders locks the
// order, Inventory ships the hold, and the answers settle the order and the note, each step in its own
// transaction. The proofs run the real adapters on a real Postgres and the production bus (outbox
// forwarder and router); the note's answer is awaited, never assumed.

package host_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/dispatchtest"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// ----- the rig ----------------------------------------------------------------------------

// ----- reading the saga -------------------------------------------------------------------

// ----- proof 1: the dispatch moves note, order and stock together -------------------------

func TestHTTP_DispatchSaga_SuccessMovesNoteOrderAndStockTogether(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgok")
	o, _, batchID := r.OneLine(t, "SG-OK", 20)

	n := r.Dispatched(t, o.NoteID, "BDX-1")
	if n.Status != "dispatching" || n.DocketNumber != "BDX-1" || n.DispatchRequestedAt == nil {
		t.Fatalf("the answer: status %q docket %q requested %v; want the note dispatching", n.Status, n.DocketNumber, n.DispatchRequestedAt)
	}
	done := r.WaitNote(t, o.NoteID, "dispatched")
	if done.DispatchFailure != nil || done.Stalled {
		t.Fatalf("a dispatched note carries failure %v stalled %v", done.DispatchFailure, done.Stalled)
	}

	if onHand, reserved := r.StockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}
	// Two movement rows for the one batch: the hold released, the goods out.
	if n, sum := r.MovementsOf(t, o.OrderID, "release"); n != 1 || sum != 10 {
		t.Fatalf("release movements %d (sum %d); want 1 (10)", n, sum)
	}
	if n, sum := r.MovementsOf(t, o.OrderID, "outbound"); n != 1 || sum != -10 {
		t.Fatalf("outbound movements %d (sum %d); want 1 (-10)", n, sum)
	}
	first := r.World(t, o)
	if !strings.Contains(first, "order[dispatched dispatched=true]") || !strings.Contains(first, `note[dispatched "BDX-1"]`) {
		t.Fatalf("world after: %s", first)
	}
	hosttest.WaitFor(t, "the release, the outbound and the note's event reach the bus", func() bool {
		return r.Bus.MovementsOf(o.OrderID, "release") == 1 && r.Bus.MovementsOf(o.OrderID, "outbound") == 1 && r.Bus.NotesOf(o.NoteID) == 1
	})
	attempt := r.AttemptOf(t, o.NoteID)
	for _, step := range []string{"ConsignmentDispatchRequestedV1", "OrderDispatchStartedV1", "OrderStockShippedV1", "OrderDispatchedV1"} {
		seen := r.Bus.SagaOf(step, o.OrderID)
		if len(seen) != 1 || seen[0].AttemptID.String() != attempt {
			t.Fatalf("%s on the bus: %d events (%v); want one of attempt %s", step, len(seen), seen, attempt)
		}
	}

	// The same docket again is a success that moves nothing a second time; another docket is refused.
	if again := r.Dispatched(t, o.NoteID, "BDX-1"); again.Status != "dispatched" {
		t.Fatalf("the same docket again: %q; want the note as it is, dispatched", again.Status)
	}
	if x := r.Dispatch(t, o.NoteID, "OTHER-DOCKET"); x.Status == http.StatusOK {
		t.Fatalf("another docket on a dispatched note was accepted: %d %s", x.Status, x.Body)
	}
	hosttest.Quiet(t)
	if second := r.World(t, o); second != first {
		t.Fatalf("a retry changed the world:\n first: %s\nsecond: %s", first, second)
	}
	if r.Bus.NotesOf(o.NoteID) != 1 || r.Bus.MovementsOf(o.OrderID, "outbound") != 1 {
		t.Fatalf("events on the bus: %d note, %d outbound; want one of each", r.Bus.NotesOf(o.NoteID), r.Bus.MovementsOf(o.OrderID, "outbound"))
	}
}

// ----- proof 2: Orders refuses ------------------------------------------------------------

func TestHTTP_DispatchSaga_OrdersRefusalFailsTheNote(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgord")

	t.Run("an order without an invoice", func(t *testing.T) {
		// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
		productID := hosttest.InvCreateProduct(t, r.F, r.Tok, "SG-NOINV", nil)
		batchID := r.Batch(t, productID, "LOT-SG-NOINV", 20)
		o := r.OrderWithNote(t, []ordersports.QuotationLineRequest{hosttest.Line(productID, "SG-NOINV")}, []string{batchID}, false)

		r.Dispatched(t, o.NoteID, "BDX-NI")
		n := r.WaitNote(t, o.NoteID, "dispatch_failed")
		if n.DispatchFailure == nil || n.DispatchFailure.Code != "order_not_invoiced" || n.DispatchFailure.FailedAt.IsZero() {
			t.Fatalf("failure %+v; want order_not_invoiced with its time", n.DispatchFailure)
		}
		if st := r.OrderState(t, o.OrderID); st != "packed" {
			t.Fatalf("the order is %q; want packed, as it was", st)
		}
		if onHand, reserved := r.StockOf(t, batchID); onHand != 20 || reserved != 10 {
			t.Fatalf("stock on hand %d reserved %d; want 20 and 10 (nothing moved)", onHand, reserved)
		}
	})

	t.Run("a cancelled order's note is failed with it and is not dispatched", func(t *testing.T) {
		// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
		c, _, cBatch := r.OneLine(t, "SG-CANC", 20)
		if x := r.F.AuthedJSON(t, http.MethodPost, c.OrderPath+"/cancel", r.Tok, ordersports.CancelOrderRequest{Reason: "changed mind", Money: "keep_as_advance"}); x.Status != http.StatusOK {
			t.Fatalf("cancel: %d %s", x.Status, x.Body)
		}
		hosttest.WaitFor(t, "the cancel releases the hold", func() bool { _, reserved := r.StockOf(t, cBatch); return reserved == 0 })
		r.WaitNote(t, c.NoteID, "failed")
		if x := r.Dispatch(t, c.NoteID, "BDX-B"); x.Status != http.StatusConflict {
			t.Fatalf("dispatch after cancel: %d %s; want 409", x.Status, x.Body)
		}
		if onHand, reserved := r.StockOf(t, cBatch); onHand != 20 || reserved != 0 {
			t.Fatalf("dispatch after cancel: on hand %d reserved %d; want 20 and 0", onHand, reserved)
		}
	})
}

// ----- proof 3: Inventory refuses and the order is given back -----------------------------

func TestHTTP_DispatchSaga_InventoryRefusalReversesTheOrder(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsginv")
	for i, c := range []struct {
		name, code string
		setup      func(t *testing.T, o hosttest.ReadyOrder, batchID string)
	}{
		{"no hold", "order_stock_not_held", func(t *testing.T, o hosttest.ReadyOrder, _ string) { r.Release(t, o.OrderID) }},
		{"an expired hold", "order_stock_expired", func(t *testing.T, _ hosttest.ReadyOrder, batchID string) { r.AgeBatch(t, batchID) }},
		{"short: 6 held of 10 confirmed", "order_stock_mismatch", func(t *testing.T, o hosttest.ReadyOrder, _ string) { r.Tamper(t, o.OrderID, "release", 4) }},
		{"over: 15 held of 10 confirmed", "order_stock_mismatch", func(t *testing.T, o hosttest.ReadyOrder, _ string) { r.Tamper(t, o.OrderID, "reservation", 5) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
			o, _, batchID := r.OneLine(t, fmt.Sprintf("SG-INV-%d", i), 20)
			c.setup(t, o, batchID)

			r.Dispatched(t, o.NoteID, "BDX-INV")
			n := r.WaitNote(t, o.NoteID, "dispatch_failed")
			if n.DispatchFailure == nil || n.DispatchFailure.Code != c.code {
				t.Fatalf("failure %+v; want %s", n.DispatchFailure, c.code)
			}
			if st := r.OrderState(t, o.OrderID); st != "invoiced" {
				t.Fatalf("the order is %q; want invoiced again", st)
			}
			if rows, _ := r.MovementsOf(t, o.OrderID, "outbound"); rows != 0 {
				t.Fatalf("%d outbound rows; want none (nothing shipped)", rows)
			}
			if onHand, _ := r.StockOf(t, batchID); onHand != 20 {
				t.Fatalf("on hand %d; want 20", onHand)
			}
			if seen := r.Bus.SagaOf("OrderStockShipRefusedV1", o.OrderID); len(seen) != 1 {
				t.Fatalf("%d ship refusals on the bus; want one", len(seen))
			}
		})
	}
}

// ----- proof 4: the next attempt ----------------------------------------------------------

func TestHTTP_DispatchSaga_AFailedNoteIsDispatchedOnTheNextAttempt(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgnext")
	o, _, batchID := r.OneLine(t, "SG-NEXT", 20)
	r.AgeBatch(t, batchID)
	r.Dispatched(t, o.NoteID, "BDX-N1")
	r.WaitNote(t, o.NoteID, "dispatch_failed")
	first := r.AttemptOf(t, o.NoteID)

	r.ReviveBatch(t, batchID)
	if n := r.Dispatched(t, o.NoteID, "BDX-N2"); n.Status != "dispatching" || n.DispatchFailure != nil {
		t.Fatalf("the next attempt: status %q failure %v; want dispatching with no failure shown", n.Status, n.DispatchFailure)
	}
	done := r.WaitNote(t, o.NoteID, "dispatched")
	if done.DocketNumber != "BDX-N2" || r.AttemptOf(t, o.NoteID) == first {
		t.Fatalf("docket %q, attempt %s (first %s); want the new docket and a new attempt", done.DocketNumber, r.AttemptOf(t, o.NoteID), first)
	}
	if onHand, reserved := r.StockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}
}

// ----- proof 5: redelivery and stale requests ---------------------------------------------

// republishSaga delivers every saga event the bus saw for the orders again; it returns how many.
func republishSaga(t *testing.T, r hosttest.TxRig, orderIDs ...string) int {
	t.Helper()
	r.Bus.Mu.Lock()
	seen := slices.Clone(r.Bus.Saga)
	r.Bus.Mu.Unlock()
	n := 0
	for _, s := range seen {
		if !slices.Contains(orderIDs, s.OrderID.String()) {
			continue
		}
		switch e := s.Event.(type) {
		case dispatchevents.ConsignmentDispatchRequestedV1:
			hosttest.Republish(t, r, dispatchevents.Topic, e)
		case ordersevents.OrderDispatchStartedV1:
			hosttest.Republish(t, r, ordersevents.Topic, e)
		case ordersevents.OrderDispatchedV1:
			hosttest.Republish(t, r, ordersevents.Topic, e)
		case ordersevents.OrderDispatchRefusedV1:
			hosttest.Republish(t, r, ordersevents.Topic, e)
		case inventoryevents.OrderStockShippedV1:
			hosttest.Republish(t, r, inventoryevents.Topic, e)
		case inventoryevents.OrderStockShipRefusedV1:
			hosttest.Republish(t, r, inventoryevents.Topic, e)
		default:
			continue
		}
		n++
	}
	return n
}

func TestHTTP_DispatchSaga_RedeliveredStepsActOnce(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgredo")
	ok, _, okBatch := r.OneLine(t, "SG-REDO-OK", 20)
	bad, _, badBatch := r.OneLine(t, "SG-REDO-BAD", 20)
	r.AgeBatch(t, badBatch)
	r.Dispatched(t, ok.NoteID, "BDX-R1")
	r.Dispatched(t, bad.NoteID, "BDX-R2")
	r.WaitNote(t, ok.NoteID, "dispatched")
	r.WaitNote(t, bad.NoteID, "dispatch_failed")
	hosttest.WaitFor(t, "both runs reached the bus", func() bool {
		return len(r.Bus.SagaOf("OrderDispatchedV1", ok.OrderID)) == 1 && len(r.Bus.SagaOf("OrderDispatchRefusedV1", bad.OrderID)) == 1
	})
	before := r.World(t, ok) + "| " + r.World(t, bad)

	// The six steps: the request, the start, the shipment, its refusal, the order's two answers.
	if again := republishSaga(t, r, ok.OrderID, bad.OrderID); again < 6 {
		t.Fatalf("republished %d saga events; want at least the six steps", again)
	}
	hosttest.WaitFor(t, "every event is delivered a second time", func() bool {
		return len(r.Bus.SagaOf("OrderDispatchStartedV1", ok.OrderID)) >= 2 && len(r.Bus.SagaOf("OrderStockShipRefusedV1", bad.OrderID)) >= 2 &&
			len(r.Bus.SagaOf("OrderDispatchedV1", ok.OrderID)) >= 2 && len(r.Bus.SagaOf("OrderDispatchRefusedV1", bad.OrderID)) >= 2
	})
	hosttest.Quiet(t)
	if after := r.World(t, ok) + "| " + r.World(t, bad); after != before {
		t.Fatalf("a redelivery changed the world:\n before: %s\n  after: %s", before, after)
	}
	if onHand, reserved := r.StockOf(t, okBatch); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want one deduction", onHand, reserved)
	}
	if n, _ := r.MovementsOf(t, ok.OrderID, "outbound"); n != 1 {
		t.Fatalf("%d outbound rows; want 1", n)
	}
	if r.Bus.NotesOf(ok.NoteID) != 1 {
		t.Fatalf("%d dispatched events of the note; want 1", r.Bus.NotesOf(ok.NoteID))
	}
}

func TestHTTP_DispatchSaga_AStaleRequestAfterAFailureShipsNothing(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgstale")
	o, _, batchID := r.OneLine(t, "SG-STALE", 20)
	r.AgeBatch(t, batchID)
	r.Dispatched(t, o.NoteID, "BDX-S")
	r.WaitNote(t, o.NoteID, "dispatch_failed")
	// The batch is good again: only the ledgers stop a late copy of the failed attempt from shipping it.
	r.ReviveBatch(t, batchID)
	if republishSaga(t, r, o.OrderID) == 0 {
		t.Fatal("no saga event to deliver again")
	}
	hosttest.Quiet(t)
	if got := r.NoteStatus(t, o.NoteID); got != "dispatch_failed" {
		t.Fatalf("the note is %q after the stale events; want dispatch_failed", got)
	}
	if st := r.OrderState(t, o.OrderID); st != "invoiced" {
		t.Fatalf("the order is %q; want invoiced", st)
	}
	if rows, _ := r.MovementsOf(t, o.OrderID, "outbound"); rows != 0 {
		t.Fatalf("%d outbound rows; want none", rows)
	}
	if onHand, reserved := r.StockOf(t, batchID); onHand != 20 || reserved != 10 {
		t.Fatalf("stock on hand %d reserved %d; want 20 and 10", onHand, reserved)
	}
}

// ----- proof 6: callers racing ------------------------------------------------------------

func TestHTTP_DispatchSaga_ConcurrentDispatchesStartOneAttempt(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgconc")
	for round := 0; round < 4; round++ {
		o, _, batchID := r.OneLine(t, fmt.Sprintf("SG-CONC-%d", round), 20)
		const workers = 10
		var wg sync.WaitGroup
		start := make(chan struct{})
		statuses := make(chan int, workers)
		errs := make(chan error, workers)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				resp, err := r.F.TryDo(t.Context(), http.MethodPost, "/api/v1/dispatch/consignment-notes/"+o.NoteID+"/dispatch", r.Tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-C"}, nil)
				errs <- err
				statuses <- resp.Status
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		close(statuses)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: request: %v", round, err)
			}
		}
		for s := range statuses {
			if s != http.StatusOK {
				t.Fatalf("round %d: status %d; want 200 for every caller of the same docket", round, s)
			}
		}
		r.WaitNote(t, o.NoteID, "dispatched")
		if onHand, reserved := r.StockOf(t, batchID); onHand != 10 || reserved != 0 {
			t.Fatalf("round %d: stock on hand %d reserved %d; want 10 and 0 (one deduction)", round, onHand, reserved)
		}
		if n, _ := r.MovementsOf(t, o.OrderID, "outbound"); n != 1 {
			t.Fatalf("round %d: %d outbound movements; want 1", round, n)
		}
		if seen := r.Bus.SagaOf("ConsignmentDispatchRequestedV1", o.OrderID); len(seen) != 1 {
			t.Fatalf("round %d: %d requests on the bus; want one attempt", round, len(seen))
		}
	}
}

func TestHTTP_DispatchSaga_CancelWhileDispatchingIsRefused(t *testing.T) {
	t.Parallel()
	// The shipment is held back at Orders' last step, so the order stays in dispatching.
	g := hosttest.NewGates(orderssubscribers.HandlerOrderStockShipped)
	r := hosttest.NewTxRigWith(t, "dsgcancel", hosttest.FulfilmentOptions{Wrap: g.Wrap, HandlerTimeout: time.Second})
	o, _, _ := r.OneLine(t, "SG-CANCEL", 20)

	r.Dispatched(t, o.NoteID, "BDX-X")
	hosttest.WaitFor(t, "the stock is shipped and the order waits for it", func() bool {
		n, _ := r.MovementsOf(t, o.OrderID, "outbound")
		return n == 1 && r.OrderState(t, o.OrderID) == "dispatching"
	})
	if x := r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/cancel", r.Tok, ordersports.CancelOrderRequest{Reason: "too late", Money: "keep_as_advance"}); x.Status != http.StatusConflict || hosttest.ErrorCode(t, x.Body) != "order_dispatch_in_progress" {
		t.Fatalf("cancel while dispatching: %d %s; want 409 order_dispatch_in_progress", x.Status, x.Body)
	}
	if x := r.Dispatch(t, o.NoteID, "ANOTHER"); x.Status != http.StatusConflict || hosttest.ErrorCode(t, x.Body) != "dispatch_in_progress" {
		t.Fatalf("another docket while dispatching: %d %s; want 409 dispatch_in_progress", x.Status, x.Body)
	}
	g.Set(true, orderssubscribers.HandlerOrderStockShipped)
	r.WaitNote(t, o.NoteID, "dispatched")
	if st := r.OrderState(t, o.OrderID); st != "dispatched" {
		t.Fatalf("the order is %q; want dispatched", st)
	}
}

func TestHTTP_DispatchSaga_ACancelledOrderFailsADispatchingNote(t *testing.T) {
	t.Parallel()
	// Orders has not yet taken the request when the order is cancelled.
	g := hosttest.NewGates(orderssubscribers.HandlerDispatchRequested)
	r := hosttest.NewTxRigWith(t, "dsgcancelled", hosttest.FulfilmentOptions{Wrap: g.Wrap, HandlerTimeout: time.Second})
	o, _, batchID := r.OneLine(t, "SG-CANCELLED", 20)

	r.Dispatched(t, o.NoteID, "BDX-Y")
	if x := r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/cancel", r.Tok, ordersports.CancelOrderRequest{Reason: "changed mind", Money: "keep_as_advance"}); x.Status != http.StatusOK {
		t.Fatalf("cancel: %d %s", x.Status, x.Body)
	}
	r.WaitNote(t, o.NoteID, "failed")
	g.Set(true, orderssubscribers.HandlerDispatchRequested)
	hosttest.Quiet(t)
	if got := r.NoteStatus(t, o.NoteID); got != "failed" {
		t.Fatalf("the note is %q after Orders' late refusal; want failed, as the cancellation left it", got)
	}
	if st := r.OrderState(t, o.OrderID); st != "cancelled" {
		t.Fatalf("the order is %q; want cancelled", st)
	}
	hosttest.WaitFor(t, "the cancel releases the hold", func() bool { _, reserved := r.StockOf(t, batchID); return reserved == 0 })
	if rows, _ := r.MovementsOf(t, o.OrderID, "outbound"); rows != 0 {
		t.Fatalf("%d outbound rows; want none", rows)
	}
}

// ----- proof 7: a stalled dispatch --------------------------------------------------------

func TestHTTP_DispatchSaga_AStalledDispatchIsSentAgain(t *testing.T) {
	t.Parallel()
	var swallow atomic.Bool
	swallow.Store(true)
	r := hosttest.NewTxRigWith(t, "dsgstall", hosttest.FulfilmentOptions{Wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if h.HandlerName() != orderssubscribers.HandlerDispatchRequested {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &swallow}
	}})
	o, _, _ := r.OneLine(t, "SG-STALL", 20)

	r.Dispatched(t, o.NoteID, "BDX-Z")
	if n := r.Note(t, o.NoteID); n.Status != "dispatching" || n.Stalled {
		t.Fatalf("a fresh request: status %q stalled %v; want dispatching, not stalled", n.Status, n.Stalled)
	}
	attempt := r.AttemptOf(t, o.NoteID)
	// No answer for longer than the bound: the note shows it, and nothing else moved.
	r.InCompany(t, func(tx pgx.Tx) error {
		return dispatchtest.BackdateDispatchRequest(t.Context(), tx, o.NoteID, 6*time.Minute)
	})
	if n := r.Note(t, o.NoteID); n.Status != "dispatching" || !n.Stalled {
		t.Fatalf("an unanswered request: status %q stalled %v; want dispatching and stalled", n.Status, n.Stalled)
	}

	swallow.Store(false)
	if n := r.Dispatched(t, o.NoteID, "BDX-Z"); n.Status != "dispatching" {
		t.Fatalf("the same docket again: %q; want dispatching", n.Status)
	}
	r.WaitNote(t, o.NoteID, "dispatched")
	if got := r.AttemptOf(t, o.NoteID); got != attempt {
		t.Fatalf("attempt %s after the resend; want the same %s", got, attempt)
	}
	if seen := r.Bus.SagaOf("ConsignmentDispatchRequestedV1", o.OrderID); len(seen) != 2 || seen[0].AttemptID != seen[1].AttemptID {
		t.Fatalf("%d requests on the bus; want the same attempt twice", len(seen))
	}
	if n, _ := r.MovementsOf(t, o.OrderID, "outbound"); n != 1 {
		t.Fatalf("%d outbound rows; want 1", n)
	}
}

// tapHandler swallows the deliveries of its handler while swallow is set (the answer never comes) and counts the
// errors it returns.
type tapHandler struct {
	cqrs.EventHandler
	swallow *atomic.Bool
	errs    *atomic.Int32
}

func (h tapHandler) Handle(ctx context.Context, event any) error {
	if h.swallow != nil && h.swallow.Load() {
		return nil
	}
	err := h.EventHandler.Handle(ctx, event)
	if err != nil && h.errs != nil {
		h.errs.Add(1)
	}
	return err
}

// newShipHandler is Inventory's shipping step, wired as the worker wires it, on the pool.
func newShipHandler(pool *pgxpool.Pool) inventorycommand.ShipOrderForDispatchHandler {
	tx := pg.NewTransactor(pool)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	return inventorycommand.NewShipOrderForDispatchHandler(tx, inventoryadapters.NewStockRequestRepository(pool, tx), inventoryadapters.NewBatchRepository(pool, tx),
		movements, movements, inventoryadapters.NewPolicyReplicaRepository(pool, tx), inventoryadapters.NewOutboxEnqueuer(), time.Now,
		func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) })
}

// ----- proof 8: one connection is enough --------------------------------------------------

// TestHTTP_DispatchSaga_EachStepCommitsOnItsOwnOnAOneConnectionPool drives every step of the saga by hand on a
// pool of ONE connection (the worker's bus cannot run on one: its forwarder holds the connection). A step that
// opened a transaction while another is open would wait for a second connection that does not exist, and
// would run into its deadline. The steps' own events still travel the real bus; no subscriber acts on them.
func TestHTTP_DispatchSaga_EachStepCommitsOnItsOwnOnAOneConnectionPool(t *testing.T) {
	t.Parallel()
	steps := []string{
		orderssubscribers.HandlerDispatchRequested, orderssubscribers.HandlerOrderStockShipped, orderssubscribers.HandlerOrderStockShipRefused,
		inventorysubscribers.HandlerOrderDispatchStarted, dispatchsubscribers.HandlerOrderDispatched, dispatchsubscribers.HandlerOrderDispatchRefused,
	}
	var idle atomic.Bool
	idle.Store(true)
	r := hosttest.NewTxRigWith(t, "dsgoneconn", hosttest.FulfilmentOptions{Wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if !slices.Contains(steps, h.HandlerName()) {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &idle}
	}})
	cfg := r.F.Pool.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("one-connection pool: %v", err)
	}
	t.Cleanup(one.Close)

	tx := pg.NewTransactor(one)
	orderRepo := ordersadapters.NewOrderRepository(one, tx)
	requests := ordersadapters.NewDispatchRequestRepository(one, tx)
	ordersOutbox := ordersadapters.NewOutboxEnqueuer()
	start := orderscommand.NewStartDispatchHandler(tx, orderRepo, requests, ordersadapters.NewCustomerAccountRepository(one, tx), ordersadapters.NewGateFacts(one, tx), ordersOutbox, time.Now)
	confirm := orderscommand.NewConfirmDispatchHandler(tx, orderRepo, requests, ordersOutbox, time.Now)
	reverse := orderscommand.NewReverseDispatchHandler(tx, orderRepo, requests, ordersOutbox, time.Now)
	ship := newShipHandler(one)
	notes := dispatchadapters.NewConsignmentNoteRepository(one, tx)
	request := dispatchcommand.NewRequestDispatchHandler(notes, bridges.CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(crmadapters.NewLeadDirectory(one, tx))},
		bridges.DispatchEwayRule{Policy: ordersadapters.NewPolicyReplicaRepository(one, tx)},
		func() string { return ids.NewV7().String() }, time.Now, messaging.SagaStalled)
	complete := dispatchcommand.NewCompleteDispatchHandler(notes, time.Now)
	fail := dispatchcommand.NewFailDispatchHandler(tx, notes, dispatchadapters.NewOrderNotesLocker(one), dispatchadapters.NewOrderReopenRepository(one), time.Now)

	// run takes one dispatch through every step and returns the refusal's reason ("" when the goods shipped).
	run := func(t *testing.T, o hosttest.ReadyOrder) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(r.TenantCtx(t), 30*time.Second)
		defer cancel()
		tid := tenancy.ID(r.Tid)
		// The request step too: the note read, the customer's address read and the note's own update.
		if err := request.Handle(ctx, dispatchcommand.RequestDispatchCommand{TenantID: tid, ConsignmentNoteID: consignmentnote.ID(o.NoteID), DocketNumber: "BDX-1C", RequestedBy: r.Actor}); err != nil {
			t.Fatalf("request (Dispatch): %v", err)
		}
		attempt := r.AttemptOf(t, o.NoteID)
		if err := start.Handle(ctx, orderscommand.StartDispatchCommand{TenantID: tid, AttemptID: dispatchrequest.ID(attempt), OrderID: order.ID(o.OrderID), ConsignmentNoteID: o.NoteID, RequestedBy: r.Actor}); err != nil {
			t.Fatalf("start (Orders): %v", err)
		}
		var started ordersevents.OrderDispatchStartedV1
		hosttest.WaitFor(t, "Orders' start reaches the bus", func() bool {
			seen := r.Bus.SagaOf("OrderDispatchStartedV1", o.OrderID)
			if len(seen) == 0 {
				return false
			}
			started, _ = seen[0].Event.(ordersevents.OrderDispatchStartedV1)
			return true
		})
		expected := make([]inventorycommand.ProductQuantity, 0, len(started.Items))
		for _, it := range started.Items {
			expected = append(expected, inventorycommand.ProductQuantity{ProductID: it.ProductID.String(), Quantity: it.Quantity})
		}
		if err := ship.Handle(ctx, inventorycommand.ShipOrderForDispatchCommand{TenantID: tid, RequestID: uuid.MustParse(attempt), OrderID: uuid.MustParse(o.OrderID),
			ConsignmentNoteID: uuid.MustParse(o.NoteID), Actor: r.Actor, Expected: expected}); err != nil {
			t.Fatalf("ship (Inventory): %v", err)
		}
		var refusal string
		hosttest.WaitFor(t, "Inventory's answer reaches the bus", func() bool {
			if seen := r.Bus.SagaOf("OrderStockShipRefusedV1", o.OrderID); len(seen) > 0 {
				refusal = seen[0].Event.(inventoryevents.OrderStockShipRefusedV1).Reason
				return true
			}
			return len(r.Bus.SagaOf("OrderStockShippedV1", o.OrderID)) > 0
		})
		if refusal == "" {
			if err := confirm.Handle(ctx, orderscommand.ConfirmDispatchCommand{TenantID: tid, AttemptID: dispatchrequest.ID(attempt)}); err != nil {
				t.Fatalf("confirm (Orders): %v", err)
			}
			if err := complete.Handle(ctx, dispatchcommand.CompleteDispatchCommand{TenantID: tid, ConsignmentNoteID: consignmentnote.ID(o.NoteID), AttemptID: attempt}); err != nil {
				t.Fatalf("complete (Dispatch): %v", err)
			}
			return ""
		}
		if err := reverse.Handle(ctx, orderscommand.ReverseDispatchCommand{TenantID: tid, AttemptID: dispatchrequest.ID(attempt), Reason: dispatchrequest.Reason(refusal)}); err != nil {
			t.Fatalf("reverse (Orders): %v", err)
		}
		code, perr := consignmentnote.ParseFailureCode(refusal)
		if perr != nil {
			t.Fatalf("failure code %q: %v", refusal, perr)
		}
		if err := fail.Handle(ctx, dispatchcommand.FailDispatchCommand{TenantID: tid, ConsignmentNoteID: consignmentnote.ID(o.NoteID), AttemptID: attempt, Code: code}); err != nil {
			t.Fatalf("fail (Dispatch): %v", err)
		}
		return refusal
	}

	o, _, batchID := r.OneLine(t, "SG-ONECONN", 20)
	if refusal := run(t, o); refusal != "" {
		t.Fatalf("refused with %q; want the goods shipped", refusal)
	}
	if got := r.NoteStatus(t, o.NoteID); got != "dispatched" {
		t.Fatalf("the note is %q; want dispatched", got)
	}
	if st := r.OrderState(t, o.OrderID); st != "dispatched" {
		t.Fatalf("the order is %q; want dispatched", st)
	}
	if onHand, reserved := r.StockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}

	// The refusal path gives the connection back too.
	e, _, eBatch := r.OneLine(t, "SG-ONECONN-EXP", 20)
	r.AgeBatch(t, eBatch)
	if refusal := run(t, e); refusal != "order_stock_expired" {
		t.Fatalf("refused with %q; want order_stock_expired", refusal)
	}
	if got := r.NoteStatus(t, e.NoteID); got != "dispatch_failed" {
		t.Fatalf("the note is %q; want dispatch_failed", got)
	}
	if st := r.OrderState(t, e.OrderID); st != "invoiced" {
		t.Fatalf("the order is %q; want invoiced again", st)
	}
}

// ----- proof 9: who asked travels with every step -----------------------------------------

func TestHTTP_DispatchSaga_CarriesTheActorAndTheImpersonationClaim(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgact")
	o, _, _ := r.OneLine(t, "SG-ACT", 20)
	_, sess := r.F.OpenImpersonation(t, r.Tid)
	claims, err := r.F.Issuer.Verify(sess.AccessToken)
	if err != nil || claims.Act == nil {
		t.Fatalf("verify session token: %v", err)
	}
	operatorID := claims.Act.Sub

	x := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+o.NoteID+"/dispatch", sess.AccessToken, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-ACT"})
	if x.Status != http.StatusOK {
		t.Fatalf("dispatch under a session: %d %s", x.Status, x.Body)
	}
	r.WaitNote(t, o.NoteID, "dispatched")
	requester := uuid.Nil
	for _, step := range []string{"ConsignmentDispatchRequestedV1", "OrderDispatchStartedV1", "OrderStockShippedV1", "OrderDispatchedV1"} {
		seen := r.Bus.SagaOf(step, o.OrderID)
		if len(seen) != 1 {
			t.Fatalf("%s: %d events on the bus; want 1", step, len(seen))
		}
		if seen[0].OperatorID != operatorID {
			t.Errorf("%s was delivered under operator %q; want the operator %q behind the session", step, seen[0].OperatorID, operatorID)
		}
		if seen[0].Membership == uuid.Nil {
			t.Errorf("%s names no member behind the work", step)
		}
		if requester == uuid.Nil {
			requester = seen[0].Membership
		} else if seen[0].Membership != requester {
			t.Errorf("%s names member %s; want the requester %s on every step", step, seen[0].Membership, requester)
		}
	}
	// The stock the saga moved is booked to the one who asked.
	var actors []string
	r.InCompany(t, func(tx pgx.Tx) (err error) {
		_, _, actors, err = inventorytest.MovementsOfTypes(t.Context(), tx, tenancy.ID(r.Tid), o.OrderID, "release", "outbound")
		return err
	})
	if got := strings.Join(actors, ","); got != requester.String() {
		t.Fatalf("the movements are booked to %q; want the requester %s", got, requester)
	}
}

// ----- proofs 10, 11: lock order across dispatches ----------------------------------------

// directedLedger answers the first look at an order's holds in a fixed direction, so a proof can
// make two orders ask for the same batches in opposite orders whatever the database returns.
type directedLedger struct {
	inventorycommand.ReservationLedger
	dir *sync.Map // order id -> +1 ascending, -1 descending batch id
}

func (l directedLedger) ListOutstandingReservationsForOrder(ctx context.Context, tid tenancy.ID, orderRef string) ([]stockmovement.OutstandingReservation, error) {
	got, err := l.ReservationLedger.ListOutstandingReservationsForOrder(ctx, tid, orderRef)
	if err != nil {
		return nil, err
	}
	d, _ := l.dir.Load(orderRef)
	if dir, ok := d.(int); ok {
		slices.SortFunc(got, func(a, b stockmovement.OutstandingReservation) int { return dir * cmp.Compare(a.BatchID, b.BatchID) })
	}
	return got, nil
}

// pausingBatches holds each batch lock for a moment (a lock-only UpdateByID persists nothing),
// so two transactions that take the same two locks in opposite orders really meet.
type pausingBatches struct{ batch.Repository }

func (p pausingBatches) UpdateByID(ctx context.Context, tid tenancy.ID, id batch.ID, fn func(*batch.Batch) (bool, error)) error {
	persisted := false
	err := p.Repository.UpdateByID(ctx, tid, id, func(b *batch.Batch) (bool, error) {
		ok, err := fn(b)
		persisted = ok
		return ok, err
	})
	if err == nil && !persisted {
		time.Sleep(150 * time.Millisecond) // arch-test:wait-justified — widens the window two opposite lock orders need to collide in; there is no event to wait for
	}
	return err
}

func TestHTTP_DispatchSaga_ConcurrentDispatchAndReleasesLeaveTheOtherOrdersHold(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRig(t, "dsgshare")
	release := r.ReleaseHandler()

	for round := 0; round < 6; round++ {
		sku := fmt.Sprintf("SG-SHARE-%d", round)
		productID := hosttest.InvCreateProduct(t, r.F, r.Tok, sku, nil)
		batchID := r.Batch(t, productID, "LOT-"+sku, 40)
		a := r.ReadyOrder(t, []ordersports.QuotationLineRequest{hosttest.Line(productID, sku)}, []string{batchID})
		b := r.ReadyOrder(t, []ordersports.QuotationLineRequest{hosttest.Line(productID, sku)}, []string{batchID})
		if _, reserved := r.StockOf(t, batchID); reserved != 20 {
			t.Fatalf("round %d: reserved %d; want both orders' 10", round, reserved)
		}

		const workers = 4
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, workers+1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, err := r.F.TryDo(t.Context(), http.MethodPost, "/api/v1/dispatch/consignment-notes/"+a.NoteID+"/dispatch", r.Tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-S"}, nil)
			if err == nil && resp.Status != http.StatusOK {
				err = fmt.Errorf("dispatch: %d %s", resp.Status, resp.Body)
			}
			errs <- err
		}()
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := release.Handle(r.TenantCtx(t), inventorycommand.ReleaseOrderStockCommand{TenantID: tenancy.ID(r.Tid), OrderID: a.OrderID, ActorMembershipID: r.Actor, Reason: "order cancelled"})
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		// The saga settles the note either way: shipped, or refused because a release got to the hold first.
		hosttest.WaitFor(t, "the note is settled", func() bool {
			s := r.NoteStatus(t, a.NoteID)
			return s == "dispatched" || s == "dispatch_failed"
		})

		// A's hold left exactly once (one release row of 10, shipped or not), B's is intact.
		if n, sum := r.MovementsOf(t, a.OrderID, "release"); n != 1 || sum != 10 {
			t.Fatalf("round %d: order A: %d release rows (sum %d); want its hold drained once", round, n, sum)
		}
		if n, sum := r.MovementsOf(t, b.OrderID, "release"); n != 0 || sum != 0 {
			t.Fatalf("round %d: order B: %d release rows (sum %d); want none", round, n, sum)
		}
		if _, reserved := r.StockOf(t, batchID); reserved != 10 {
			t.Fatalf("round %d: reserved %d; want B's 10 intact", round, reserved)
		}
		onHand, _ := r.StockOf(t, batchID)
		outRows, _ := r.MovementsOf(t, a.OrderID, "outbound")
		shipped := r.NoteStatus(t, a.NoteID) == "dispatched"
		if shipped != (outRows == 1) || (shipped && onHand != 30) || (!shipped && onHand != 40) {
			t.Fatalf("round %d: note shipped %v, on hand %d, %d outbound rows for A", round, shipped, onHand, outRows)
		}
		if st := r.OrderState(t, a.OrderID); (shipped && st != "dispatched") || (!shipped && st != "invoiced") {
			t.Fatalf("round %d: order A is %q with the note shipped %v", round, st, shipped)
		}
	}
}

func TestHTTP_DispatchSaga_OppositeLineOrderDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	// The database may hand both orders their batches in the same order, so the first look is directed:
	// ascending for one order, descending for the other. Without the id sort in the lock routine the two
	// transactions take the two locks in opposite orders and deadlock (SQLSTATE 40P01); with it they queue.
	dirs := &sync.Map{}
	var shipErrs atomic.Int32
	r := hosttest.NewTxRigWith(t, "dsglock", hosttest.FulfilmentOptions{
		ShipLedger: func(l inventorycommand.ReservationLedger) inventorycommand.ReservationLedger {
			return directedLedger{ReservationLedger: l, dir: dirs}
		},
		ShipBatches: func(b batch.Repository) batch.Repository { return pausingBatches{Repository: b} },
		Wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
			if h.HandlerName() != inventorysubscribers.HandlerOrderDispatchStarted {
				return h
			}
			return tapHandler{EventHandler: h, errs: &shipErrs}
		},
	})
	for round := 0; round < 3; round++ {
		skuX, skuY := fmt.Sprintf("SG-LOCK-X%d", round), fmt.Sprintf("SG-LOCK-Y%d", round)
		px, py := hosttest.InvCreateProduct(t, r.F, r.Tok, skuX, nil), hosttest.InvCreateProduct(t, r.F, r.Tok, skuY, nil)
		bx, by := r.Batch(t, px, "LOT-"+skuX, 40), r.Batch(t, py, "LOT-"+skuY, 40)
		// The same two batches, the lines in opposite order.
		first := r.ReadyOrder(t, []ordersports.QuotationLineRequest{hosttest.Line(px, skuX), hosttest.Line(py, skuY)}, []string{bx, by})
		second := r.ReadyOrder(t, []ordersports.QuotationLineRequest{hosttest.Line(py, skuY), hosttest.Line(px, skuX)}, []string{bx, by})
		dirs.Store(first.OrderID, 1)
		dirs.Store(second.OrderID, -1)

		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, o := range []hosttest.ReadyOrder{first, second} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if x := r.Dispatch(t, o.NoteID, "BDX-L"); x.Status != http.StatusOK {
					t.Errorf("round %d: dispatch: %d %s", round, x.Status, x.Body)
				}
			}()
		}
		close(start)
		wg.Wait()
		r.WaitNote(t, first.NoteID, "dispatched")
		r.WaitNote(t, second.NoteID, "dispatched")
		for _, b := range []string{bx, by} {
			if onHand, reserved := r.StockOf(t, b); onHand != 20 || reserved != 0 {
				t.Fatalf("round %d: batch on hand %d reserved %d; want 20 and 0", round, onHand, reserved)
			}
		}
	}
	// A deadlock would be retried and settle anyway: the step must not have failed at all.
	if n := shipErrs.Load(); n != 0 {
		t.Fatalf("the shipping step failed %d times; want none (a deadlock is SQLSTATE 40P01)", n)
	}
}

// ----- proof 12: the pack touches no stock ------------------------------------------------

func TestHTTP_DispatchSaga_ALateOrReplayedOrderPackedChangesNoStock(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "dispatchtx10")
	tok := reg.AccessToken
	rec := &hosttest.BusRecorder{}
	stack := hosttest.StartFulfilmentStackWith(t, f.Pool, hosttest.FulfilmentOptions{Extra: rec.Handlers()})
	productID := hosttest.InvCreateProduct(t, f, tok, "TX-PACKED", nil)
	add := hosttest.InvAddBatch(t, f, tok, productID, "LOT-1", hosttest.ValidBatchExpiry(), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	stock := func() (onHand, reserved float64) {
		b := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).Body)
		onHand, _ = b["quantity_on_hand"].(float64)
		reserved, _ = b["quantity_reserved"].(float64)
		return onHand, reserved
	}
	orderID, orderPath := hosttest.ConfirmedOrderOn(t, f, tok, productID, "TX-PACKED")
	hosttest.WaitFor(t, "the confirmed order reserves 10 units", func() bool { _, r := stock(); return r == 10 })

	hosttest.EnsureStockHeld(t, f, tok, orderPath) // before the pause: the answer arrives as an event

	// The pack's events are delivered late.
	stack.Pause()
	if x := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); x.Status != http.StatusOK {
		t.Fatalf("pack: %d %s", x.Status, x.Body)
	}
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("after the pack: on hand %v reserved %v; want 20 and 10", onHand, reserved)
	}
	stack.Resume()
	hosttest.WaitFor(t, "the late pack event invoiced the order and made its note", func() bool {
		var ord ordersports.OrderDto
		if err := json.Unmarshal(f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil).Body, &ord); err != nil {
			return false
		}
		return ord.State == "invoiced"
	})
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("after the late pack event: on hand %v reserved %v; want 20 and 10", onHand, reserved)
	}

	// The same pack event delivered again.
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(reg.TenantID), func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, ordersevents.Topic, uuid.MustParse(reg.TenantID), []ordersevents.Event{ordersevents.OrderPackedV1{
			OrderID: orderID, TenantIDClaim: uuid.MustParse(reg.TenantID), BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
			PackedAtUTC: time.Now().UTC(), PackedByMembershipID: reg.MembershipID,
		}})
	}); err != nil {
		t.Fatalf("publish the pack event again: %v", err)
	}
	hosttest.WaitFor(t, "the pack event is delivered twice (late, then again)", func() bool { return rec.PackedOf(orderID) == 2 })
	time.Sleep(1500 * time.Millisecond) // arch-test:wait-justified — negative proof: a delivery that must not change stock has no event to wait for
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("after the replayed pack event: on hand %v reserved %v; want 20 and 10", onHand, reserved)
	}
	var movements int64
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(reg.TenantID), func(_ context.Context, tx pgx.Tx) (err error) {
		movements, _, _, err = inventorytest.MovementsOfTypes(t.Context(), tx, tenancy.ID(reg.TenantID), orderID, "release", "outbound")
		return err
	}); err != nil {
		t.Fatalf("movements: %v", err)
	}
	if movements != 0 {
		t.Fatalf("%d release/outbound movements before any dispatch; want none", movements)
	}
}

// ----- Q8 / M8: the hold must equal what the order confirmed -----------------------------------

// failOutboxInserts installs (or removes) a trigger, as the database owner, that makes every
// insert into the shared outbox fail: a real failure of the one statement that writes the
// events of the dispatch.
func failOutboxInserts(t *testing.T, pool *pgxpool.Pool, on bool) {
	t.Helper()
	dsn, ok := hosttest.OwnerDSNs.Load(pool)
	if !ok {
		t.Fatal("no owner connection recorded for this fixture")
	}
	// Not cancelled: the trigger is also removed from a t.Cleanup, which runs after t.Context() is done.
	conn, err := pgx.Connect(context.WithoutCancel(t.Context()), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	ctx, q := context.WithoutCancel(t.Context()), tsdb.New(conn)
	if !on {
		if err := q.DropFailOutboxFunction(ctx); err != nil {
			t.Fatalf("remove the outbox trigger: %v", err)
		}
		return
	}
	if err := q.CreateFailOutboxFunction(ctx); err != nil {
		t.Fatalf("install the outbox trigger function: %v", err)
	}
	if err := q.CreateFailOutboxTrigger(ctx); err != nil {
		t.Fatalf("install the outbox trigger: %v", err)
	}
}

// ----- proof 13: Orders refuses before the cancel reaches the note ------------------------

// TestHTTP_DispatchSaga_OrdersRefusesACancelledOrderBeforeTheCancelReachesTheNote holds the note's compensation
// for the cancelled order (its first delivery is dropped, the late copy comes below), so the order of events is fixed: the order is cancelled, the note is dispatched
// while still pending, Orders refuses (order_not_dispatchable) and the note ends dispatch_failed with that code.
// Only then does the cancel reach the note, which ends failed.
func TestHTTP_DispatchSaga_OrdersRefusesACancelledOrderBeforeTheCancelReachesTheNote(t *testing.T) {
	t.Parallel()
	var late atomic.Bool
	late.Store(true)
	r := hosttest.NewTxRigWith(t, "dsgcancelfirst", hosttest.FulfilmentOptions{Wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if h.HandlerName() != dispatchsubscribers.HandlerOrderCancelled {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &late} // the cancel is delivered late, below
	}})
	o, _, batchID := r.OneLine(t, "SG-CANCELFIRST", 20)

	if x := r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/cancel", r.Tok, ordersports.CancelOrderRequest{Reason: "changed mind", Money: "keep_as_advance"}); x.Status != http.StatusOK {
		t.Fatalf("cancel: %d %s", x.Status, x.Body)
	}
	if n := r.Note(t, o.NoteID); n.Status != "pending" {
		t.Fatalf("the note is %q; want pending (its compensation is held back)", n.Status)
	}
	r.Dispatched(t, o.NoteID, "BDX-CF")
	n := r.WaitNote(t, o.NoteID, "dispatch_failed")
	if n.DispatchFailure == nil || n.DispatchFailure.Code != "order_not_dispatchable" {
		t.Fatalf("failure %+v; want order_not_dispatchable", n.DispatchFailure)
	}
	if st := r.OrderState(t, o.OrderID); st != "cancelled" {
		t.Fatalf("the order is %q; want cancelled", st)
	}
	if rows, _ := r.MovementsOf(t, o.OrderID, "outbound"); rows != 0 {
		t.Fatalf("%d outbound rows; want none", rows)
	}

	late.Store(false)
	hosttest.Republish(t, r, ordersevents.Topic, ordersevents.OrderCancelledV1{OrderID: o.OrderID, TenantIDClaim: uuid.MustParse(r.Tid), PriorState: "invoiced", Reason: "changed mind",
		CancelledAtUTC: time.Now().UTC(), CancelledByMembership: r.Actor.String()})
	if done := r.WaitNote(t, o.NoteID, "failed"); done.DispatchFailure != nil {
		t.Fatalf("a failed note shows the dispatch failure %+v", done.DispatchFailure)
	}
	hosttest.WaitFor(t, "the cancel releases the hold", func() bool { _, reserved := r.StockOf(t, batchID); return reserved == 0 })
	if onHand, _ := r.StockOf(t, batchID); onHand != 20 {
		t.Fatalf("on hand %d; want 20", onHand)
	}
}

// ----- proof 14: a fault in the pivot step commits nothing --------------------------------

// TestHTTP_DispatchSaga_AFaultInTheShippingStepCommitsNothingAndTheRetryShipsOnce makes the one outbox insert of
// Inventory's shipping step fail (a real trigger), so the step's stock, ledger row and answer must all roll
// back; the note stays dispatching with nothing shipped. Once the fault is gone the same delivery ships the
// hold once and the saga settles the note.
func TestHTTP_DispatchSaga_AFaultInTheShippingStepCommitsNothingAndTheRetryShipsOnce(t *testing.T) {
	t.Parallel()
	var idle atomic.Bool
	idle.Store(true)
	r := hosttest.NewTxRigWith(t, "dsgpivot", hosttest.FulfilmentOptions{Wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if h.HandlerName() != inventorysubscribers.HandlerOrderDispatchStarted {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &idle} // the shipping step is called by hand below
	}})
	o, _, batchID := r.OneLine(t, "SG-PIVOT", 20)
	r.Dispatched(t, o.NoteID, "BDX-PV")
	attempt := r.AttemptOf(t, o.NoteID)
	var started ordersevents.OrderDispatchStartedV1
	hosttest.WaitFor(t, "Orders' start reaches the bus", func() bool {
		seen := r.Bus.SagaOf("OrderDispatchStartedV1", o.OrderID)
		if len(seen) == 0 {
			return false
		}
		started, _ = seen[0].Event.(ordersevents.OrderDispatchStartedV1)
		return true
	})
	expected := make([]inventorycommand.ProductQuantity, 0, len(started.Items))
	for _, it := range started.Items {
		expected = append(expected, inventorycommand.ProductQuantity{ProductID: it.ProductID.String(), Quantity: it.Quantity})
	}
	cmd := inventorycommand.ShipOrderForDispatchCommand{TenantID: tenancy.ID(r.Tid), RequestID: uuid.MustParse(attempt), OrderID: uuid.MustParse(o.OrderID),
		ConsignmentNoteID: uuid.MustParse(o.NoteID), Actor: r.Actor, Expected: expected}
	ship := newShipHandler(r.F.Pool)
	ctx, cancel := context.WithTimeout(r.TenantCtx(t), 30*time.Second)
	defer cancel()

	t.Cleanup(func() { failOutboxInserts(t, r.F.Pool, false) }) // first: whatever fails below, even the install, the fixture is left clean
	failOutboxInserts(t, r.F.Pool, true)
	err := ship.Handle(ctx, cmd)
	failOutboxInserts(t, r.F.Pool, false) // the fault is gone before the retry
	if err == nil {
		t.Fatal("the shipping step succeeded with its outbox failing; want the fault returned")
	}
	if onHand, reserved := r.StockOf(t, batchID); onHand != 20 || reserved != 10 {
		t.Fatalf("after the fault: stock on hand %d reserved %d; want 20 and 10", onHand, reserved)
	}
	if rel, _ := r.MovementsOf(t, o.OrderID, "release"); rel != 0 {
		t.Fatalf("after the fault: %d release rows; want none", rel)
	}
	if out, _ := r.MovementsOf(t, o.OrderID, "outbound"); out != 0 {
		t.Fatalf("after the fault: %d outbound rows; want none", out)
	}
	var decided bool
	r.InCompany(t, func(tx pgx.Tx) (err error) {
		decided, err = inventorytest.StockRequestExists(t.Context(), tx, tenancy.ID(r.Tid), attempt)
		return err
	})
	if decided {
		t.Fatal("after the fault: the stock request was decided; want none (the request was not decided)")
	}
	hosttest.Quiet(t)
	if len(r.Bus.SagaOf("OrderStockShippedV1", o.OrderID)) != 0 || len(r.Bus.SagaOf("OrderStockShipRefusedV1", o.OrderID)) != 0 {
		t.Fatal("after the fault: an answer reached the bus")
	}
	if got := r.NoteStatus(t, o.NoteID); got != "dispatching" {
		t.Fatalf("after the fault: the note is %q; want dispatching", got)
	}

	// The delivery is retried: the hold ships once and the saga settles.
	if err := ship.Handle(ctx, cmd); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	r.WaitNote(t, o.NoteID, "dispatched")
	if onHand, reserved := r.StockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("after the retry: stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}
	if out, _ := r.MovementsOf(t, o.OrderID, "outbound"); out != 1 {
		t.Fatalf("after the retry: %d outbound rows; want 1", out)
	}
	if rel, _ := r.MovementsOf(t, o.OrderID, "release"); rel != 1 {
		t.Fatalf("after the retry: %d release rows; want 1", rel)
	}
	if got := len(r.Bus.SagaOf("OrderStockShippedV1", o.OrderID)); got != 1 {
		t.Fatalf("after the retry: %d OrderStockShippedV1 published; want exactly 1", got)
	}
}
