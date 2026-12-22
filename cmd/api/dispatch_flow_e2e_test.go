//go:build integration

// arch-test:no-timeout-needed — newE2EFixture bounds container startup;
// per-request HTTP uses t.Context().

// End-to-end HTTP contract test for the Dispatch surface: consignment-note
// create (manual route) → reads → carrier status lifecycle through the real
// ServeMux + authz gates.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/actor"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// TestE2E_Dispatch_ConsignmentLifecycle drives create → get-by-order →
// dispatch(docket) → in-transit → delivered, then proves terminal-state 409
// and idempotent re-create (200 already_existed).
func TestE2E_Dispatch_ConsignmentLifecycle(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "dispatchflow")
	tok := owner.AccessToken
	orderID := invoicedOrderID(t, f, tok, "DISP-FLOW")

	// Create the slot.
	resp := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if resp.status != http.StatusCreated {
		t.Fatalf("create: status %d body %s", resp.status, resp.body)
	}
	var created dispatchports.CreateConsignmentNoteResponse
	if err := json.Unmarshal(resp.body, &created); err != nil {
		t.Fatalf("create decode: %v", err)
	}
	if created.AlreadyExisted {
		t.Fatal("fresh create flagged already_existed")
	}

	// Idempotent re-create for the same order → 200 + already_existed.
	resp = f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if resp.status != http.StatusOK {
		t.Fatalf("re-create: status %d want 200 body %s", resp.status, resp.body)
	}

	// Get by order.
	resp = f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes?order_id="+orderID, tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("get by order: status %d body %s", resp.status, resp.body)
	}
	var note dispatchports.ConsignmentNoteDto
	if err := json.Unmarshal(resp.body, &note); err != nil {
		t.Fatalf("get decode: %v", err)
	}
	if note.Status != "pending" || note.ID != created.ConsignmentNoteID {
		t.Fatalf("note status=%s id=%s want pending/%s", note.Status, note.ID, created.ConsignmentNoteID)
	}

	base := "/api/v1/dispatch/consignment-notes/" + note.ID

	// pending → dispatching → dispatched (docket) → in_transit → delivered.
	resp = f.authedJSON(t, http.MethodPost, base+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BD-12345"})
	if resp.status != http.StatusOK {
		t.Fatalf("dispatch: status %d body %s", resp.status, resp.body)
	}
	waitFor(t, "the dispatch saga settles the note", func() bool {
		var n dispatchports.ConsignmentNoteDto
		return json.Unmarshal(f.authedJSON(t, http.MethodGet, base, tok, nil).body, &n) == nil && n.Status == "dispatched"
	})
	for _, step := range []string{"/in-transit", "/delivered"} {
		resp = f.authedJSON(t, http.MethodPost, base+step, tok, nil)
		if resp.status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", step, resp.status, resp.body)
		}
	}

	resp = f.authedJSON(t, http.MethodGet, base, tok, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("get by id: status %d body %s", resp.status, resp.body)
	}
	if err := json.Unmarshal(resp.body, &note); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if note.Status != "delivered" || note.DocketNumber != "BD-12345" {
		t.Fatalf("note status=%s docket=%s want delivered/BD-12345", note.Status, note.DocketNumber)
	}

	// Terminal guard: failing a delivered note → 409.
	resp = f.authedJSON(t, http.MethodPost, base+"/failed", tok, dispatchports.MarkFailedRequest{Reason: "late"})
	if resp.status != http.StatusConflict {
		t.Fatalf("fail delivered: status %d want 409 body %s", resp.status, resp.body)
	}

	// Anonymous → 401.
	resp = f.authedJSON(t, http.MethodGet, base, "", nil)
	if resp.status != http.StatusUnauthorized {
		t.Fatalf("anon get: status %d want 401", resp.status)
	}
}

// orderEventStacks remembers the pools that already run the order event stack, so a test that builds
// several orders starts it once.
var orderEventStacks sync.Map

// orderEventRecorders holds, per pool, the observer of the bus the order event stack was started with.
var orderEventRecorders sync.Map

// orderEventStackHandler is the set of handlers the order event stack runs: the stock pair, the dispatch saga's five
// steps, the note's compensation for a cancelled order, the cheque token (an order takes a cleared cheque line as
// its token by event), the invoice's money step (an issued invoice opens its receivable by event), the token saga and the
// order's step of a token receipt's cancel.
func orderEventStackHandler(name string) bool {
	return slices.Contains([]string{
		inventorysubscribers.HandlerReserveStock, inventorysubscribers.HandlerReserveStockOnRetry, inventorysubscribers.HandlerReleaseStock,
		orderssubscribers.HandlerStockReserved, orderssubscribers.HandlerStockReservationFailed,
		inventorysubscribers.HandlerOrderDispatchStarted,
		orderssubscribers.HandlerDispatchRequested, orderssubscribers.HandlerOrderStockShipped, orderssubscribers.HandlerOrderStockShipRefused,
		dispatchsubscribers.HandlerOrderDispatched, dispatchsubscribers.HandlerOrderDispatchRefused,
		dispatchsubscribers.HandlerOrderCancelled,
		orderssubscribers.HandlerTakeChequeToken, orderssubscribers.HandlerReturnChequeToken,
		orderssubscribers.HandlerOpenInvoiceReceivable,
		orderssubscribers.HandlerAcceptTokenReceipt, orderssubscribers.HandlerHoldEarmark, orderssubscribers.HandlerReleaseEarmark,
		orderssubscribers.HandlerApplyReceiptCancel,
		// a cancelled order's money: the cancel's settlement (T10)
		orderssubscribers.HandlerCancelCompensation,
		// an order sent back to quotation: Inventory releases, the order waits for the answer, Dispatch withdraws the note
		inventorysubscribers.HandlerReleaseOnOrderReopened, orderssubscribers.HandlerStockReleased, dispatchsubscribers.HandlerWithdrawOnOrderReopened,
	}, name)
}

// busRecorder observes, through the production bus, the events a dispatch publishes: the
// stock movements and the note's dispatched event (and the pack events). Nothing reads the
// outbox table (ADR 0062 Amendment 1).
type busRecorder struct {
	mu        sync.Mutex
	movements []inventoryevents.StockMovementLoggedV1
	notes     []dispatchevents.ConsignmentNoteDispatchedV1
	packed    []ordersevents.OrderPackedV1
	saga      []sagaSeen
}

func (b *busRecorder) handlers() []cqrs.EventHandler {
	return []cqrs.EventHandler{
		cqrs.NewEventHandler("test.recorder.StockMovementLogged", func(_ context.Context, e *inventoryevents.StockMovementLoggedV1) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.movements = append(b.movements, *e)
			return nil
		}),
		cqrs.NewEventHandler("test.recorder.ConsignmentNoteDispatched", func(_ context.Context, e *dispatchevents.ConsignmentNoteDispatchedV1) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.notes = append(b.notes, *e)
			return nil
		}),
		cqrs.NewEventHandler("test.recorder.OrderPacked", func(_ context.Context, e *ordersevents.OrderPackedV1) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.packed = append(b.packed, *e)
			return nil
		}),
		sagaRecorder(b, func(e *dispatchevents.ConsignmentDispatchRequestedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, e.RequestedByMembership
		}),
		sagaRecorder(b, func(e *dispatchevents.ConsignmentDispatchFailedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, e.RequestedByMembership
		}),
		sagaRecorder(b, func(e *ordersevents.OrderDispatchStartedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, e.RequestedByMembership
		}),
		sagaRecorder(b, func(e *ordersevents.OrderDispatchedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, e.DispatchedByMembership
		}),
		sagaRecorder(b, func(e *ordersevents.OrderDispatchRefusedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, uuid.Nil
		}),
		sagaRecorder(b, func(e *inventoryevents.OrderStockShippedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, e.ShippedByMembership
		}),
		sagaRecorder(b, func(e *inventoryevents.OrderStockShipRefusedV1) (uuid.UUID, uuid.UUID, uuid.UUID) {
			return e.OrderID, e.AttemptID, uuid.Nil
		}),
	}
}

// sagaSeen is one saga event on the bus: which step, of which order and attempt, and who the delivery says started
// the work (the person and the operator of an impersonation claim restored onto its context).
type sagaSeen struct {
	step       string
	orderID    uuid.UUID
	attemptID  uuid.UUID
	membership uuid.UUID
	person     string
	operatorID string
	event      any
}

// sagaRecorder observes one saga event type. The step name is the event type's name, so a test asks for it.
func sagaRecorder[E any](b *busRecorder, ids func(*E) (order, attempt, membership uuid.UUID)) cqrs.EventHandler {
	step := reflect.TypeFor[E]().Name()
	return cqrs.NewEventHandler("test.recorder."+step, func(ctx context.Context, e *E) error {
		order, attempt, member := ids(e)
		person, _ := actor.PersonFromContext(ctx)
		claim, _ := actclaim.FromContext(ctx)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.saga = append(b.saga, sagaSeen{step: step, orderID: order, attemptID: attempt, membership: member, person: person, operatorID: claim.OperatorID, event: *e})
		return nil
	})
}

// sagaOf is the saga events of one step and order seen on the bus, in arrival order.
func (b *busRecorder) sagaOf(step, orderID string) []sagaSeen {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []sagaSeen
	for _, s := range b.saga {
		if s.step == step && s.orderID.String() == orderID {
			out = append(out, s)
		}
	}
	return out
}

// movementsOf counts the stock movement events of one order and type seen on the bus.
func (b *busRecorder) movementsOf(orderID, typ string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, m := range b.movements {
		if m.SourceReference != nil && *m.SourceReference == orderID && m.Type == typ {
			n++
		}
	}
	return n
}

// notesOf counts the dispatched events of one note seen on the bus.
func (b *busRecorder) notesOf(noteID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, e := range b.notes {
		if e.ConsignmentNoteID.String() == noteID {
			n++
		}
	}
	return n
}

// packedOf counts the pack events of one order seen on the bus.
func (b *busRecorder) packedOf(orderID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, e := range b.packed {
		if e.OrderID == orderID {
			n++
		}
	}
	return n
}

// startOrderEventStack runs the production outbox forwarder and router with the handlers that move an order by
// event ([orderEventStackHandler]): the two stock handlers, the dispatch saga's (a confirmed order reserves its
// stock, a cancelled order releases it, and a dispatch request is decided by Orders and Inventory and settled on
// the note), the cheque token (a cleared cheque line pays the order's token, a return memo gives it back) and the invoice's
// money step (an issued invoice opens its receivable and the held token is applied to it), and the token saga (a
// receipt recorded for an order reaches the order, and the money side holds or releases it).
// Nothing else happens on its own (no auto-invoice, no consignment note), so a test drives the invoice and the
// note through the API. It is started once per pool.
func startOrderEventStack(t *testing.T, pool *pgxpool.Pool) *fulfilmentStack {
	t.Helper()
	return startOrderEventStackKeeping(t, pool, orderEventStackHandler)
}

// startOrderEventStackKeeping is [startOrderEventStack] with the handlers keep answers true for (a test that leaves one
// answer out, to see the step wait for it). Like it, it is started once per pool.
func startOrderEventStackKeeping(t *testing.T, pool *pgxpool.Pool, keep func(handlerName string) bool) *fulfilmentStack {
	t.Helper()
	if v, loaded := orderEventStacks.Load(pool); loaded {
		return v.(*fulfilmentStack)
	}
	rec := &busRecorder{}
	stack := startFulfilmentStackWith(t, pool, fulfilmentOptions{
		keep:  keep,
		extra: rec.handlers(),
	})
	orderEventStacks.Store(pool, stack)
	orderEventRecorders.Store(pool, rec)
	return stack
}

// invoicedOrderID makes a real order that holds 10 units of valid stock and has a tax invoice
// (quote, approve, token payment, confirm and its reservation, pack, manual invoice) and
// returns its id: a consignment note is dispatched only for an order with an invoice (review
// G2d B1) and a hold to ship (the dispatch saga, ADR 0086).
func invoicedOrderID(t *testing.T, f e2eFixture, tok, sku string) string {
	t.Helper()
	orderID, orderPath := packedOrderID(t, f, tok, sku)
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.status != http.StatusOK {
		t.Fatalf("invoice: %d %s", r.status, r.body)
	}
	waitForInvoiceReceivable(t, f, tok, orderPath)
	return orderID
}

// packedOrderID is [invoicedOrderID] up to the pack: a real order that holds 10 units of valid stock,
// packed and not yet invoiced; it returns its id and path.
func packedOrderID(t *testing.T, f e2eFixture, tok, sku string) (orderID, orderPath string) {
	t.Helper()
	startOrderEventStack(t, f.Pool)
	productID := invCreateProduct(t, f, tok, sku, nil)
	now := time.Now().UTC()
	add := invAddBatch(t, f, tok, productID, "LOT-"+sku, expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	orderID, orderPath = confirmedOrderOn(t, f, tok, productID, sku)
	waitFor(t, "the confirmed order reserves 10 units", func() bool {
		b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
		r, _ := b["quantity_reserved"].(float64)
		return r == 10
	})
	ensureStockHeld(t, f, tok, orderPath)
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.status, r.body)
	}
	return orderID, orderPath
}
