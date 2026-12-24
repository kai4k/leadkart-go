//go:build integration

package hosttest

import (
	"context"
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
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// orderEventStacks remembers the pools that already run the order event stack, so a test that builds
// several orders starts it once.
var orderEventStacks sync.Map

// orderEventRecorders holds, per pool, the observer of the bus the order event stack was started with.
var orderEventRecorders sync.Map

// orderEventStackHandler is the set of handlers the order event stack runs: the stock pair, the dispatch saga's five
// steps, the note's compensation for a cancelled order, the cheque token (an order takes a cleared cheque line as
// its token by event), the invoice's money step (an issued invoice opens its receivable by event), the token saga and the
// order's step of a token receipt's cancel.
func OrderEventStackHandler(name string) bool {
	return slices.Contains([]string{
		inventorysubscribers.HandlerReserveStock, inventorysubscribers.HandlerReserveStockOnRetry, inventorysubscribers.HandlerReleaseStock,
		orderssubscribers.HandlerStockReserved, orderssubscribers.HandlerStockReservationFailed,
		inventorysubscribers.HandlerOrderDispatchStarted, inventorysubscribers.HandlerSalesReturnRequested,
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
type BusRecorder struct {
	Mu        sync.Mutex
	movements []inventoryevents.StockMovementLoggedV1
	notes     []dispatchevents.ConsignmentNoteDispatchedV1
	packed    []ordersevents.OrderPackedV1
	Saga      []sagaSeen
}

func (b *BusRecorder) Handlers() []cqrs.EventHandler {
	return []cqrs.EventHandler{
		cqrs.NewEventHandler("test.recorder.StockMovementLogged", func(_ context.Context, e *inventoryevents.StockMovementLoggedV1) error {
			b.Mu.Lock()
			defer b.Mu.Unlock()
			b.movements = append(b.movements, *e)
			return nil
		}),
		cqrs.NewEventHandler("test.recorder.ConsignmentNoteDispatched", func(_ context.Context, e *dispatchevents.ConsignmentNoteDispatchedV1) error {
			b.Mu.Lock()
			defer b.Mu.Unlock()
			b.notes = append(b.notes, *e)
			return nil
		}),
		cqrs.NewEventHandler("test.recorder.OrderPacked", func(_ context.Context, e *ordersevents.OrderPackedV1) error {
			b.Mu.Lock()
			defer b.Mu.Unlock()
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
	OrderID    uuid.UUID
	AttemptID  uuid.UUID
	Membership uuid.UUID
	person     string
	OperatorID string
	Event      any
}

// sagaRecorder observes one saga event type. The step name is the event type's name, so a test asks for it.
func sagaRecorder[E any](b *BusRecorder, ids func(*E) (order, attempt, membership uuid.UUID)) cqrs.EventHandler {
	step := reflect.TypeFor[E]().Name()
	return cqrs.NewEventHandler("test.recorder."+step, func(ctx context.Context, e *E) error {
		order, attempt, member := ids(e)
		person, _ := actor.PersonFromContext(ctx)
		claim, _ := actclaim.FromContext(ctx)
		b.Mu.Lock()
		defer b.Mu.Unlock()
		b.Saga = append(b.Saga, sagaSeen{step: step, OrderID: order, AttemptID: attempt, Membership: member, person: person, OperatorID: claim.OperatorID, Event: *e})
		return nil
	})
}

// sagaOf is the saga events of one step and order seen on the bus, in arrival order.
func (b *BusRecorder) SagaOf(step, orderID string) []sagaSeen {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	var out []sagaSeen
	for _, s := range b.Saga {
		if s.step == step && s.OrderID.String() == orderID {
			out = append(out, s)
		}
	}
	return out
}

// movementsOf counts the stock movement events of one order and type seen on the bus.
func (b *BusRecorder) MovementsOf(orderID, typ string) int {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	n := 0
	for _, m := range b.movements {
		if m.SourceReference != nil && *m.SourceReference == orderID && m.Type == typ {
			n++
		}
	}
	return n
}

// notesOf counts the dispatched events of one note seen on the bus.
func (b *BusRecorder) NotesOf(noteID string) int {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	n := 0
	for _, e := range b.notes {
		if e.ConsignmentNoteID.String() == noteID {
			n++
		}
	}
	return n
}

// packedOf counts the pack events of one order seen on the bus.
func (b *BusRecorder) PackedOf(orderID string) int {
	b.Mu.Lock()
	defer b.Mu.Unlock()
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
func StartOrderEventStack(t *testing.T, pool *pgxpool.Pool) *fulfilmentStack {
	t.Helper()
	return StartOrderEventStackKeeping(t, pool, OrderEventStackHandler)
}

// startOrderEventStackKeeping is [startOrderEventStack] with the handlers keep answers true for (a test that leaves one
// answer out, to see the step wait for it). Like it, it is started once per pool.
func StartOrderEventStackKeeping(t *testing.T, pool *pgxpool.Pool, keep func(handlerName string) bool) *fulfilmentStack {
	t.Helper()
	if v, loaded := orderEventStacks.Load(pool); loaded {
		return v.(*fulfilmentStack)
	}
	rec := &BusRecorder{}
	stack := StartFulfilmentStackWith(t, pool, FulfilmentOptions{
		Keep:  keep,
		Extra: rec.Handlers(),
	})
	orderEventStacks.Store(pool, stack)
	orderEventRecorders.Store(pool, rec)
	return stack
}

// invoicedOrderID makes a real order that holds 10 units of valid stock and has a tax invoice
// (quote, approve, token payment, confirm and its reservation, pack, manual invoice) and
// returns its id: a consignment note is dispatched only for an order with an invoice (review
// G2d B1) and a hold to ship (the dispatch saga, ADR 0086).
func InvoicedOrderID(t *testing.T, f HTTPFixture, tok, sku string) string {
	t.Helper()
	orderID, orderPath := PackedOrderID(t, f, tok, sku)
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("invoice: %d %s", r.Status, r.Body)
	}
	waitForInvoiceReceivable(t, f, tok, orderPath)
	return orderID
}

// packedOrderID is [invoicedOrderID] up to the pack: a real order that holds 10 units of valid stock,
// packed and not yet invoiced; it returns its id and path.
func PackedOrderID(t *testing.T, f HTTPFixture, tok, sku string) (orderID, orderPath string) {
	t.Helper()
	StartOrderEventStack(t, f.Pool)
	productID := InvCreateProduct(t, f, tok, sku, nil)
	now := time.Now().UTC()
	add := InvAddBatch(t, f, tok, productID, "LOT-"+sku, expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := InvObj(t, add.Body)["batch_id"].(string)
	orderID, orderPath = ConfirmedOrderOn(t, f, tok, productID, sku)
	WaitFor(t, "the confirmed order reserves 10 units", func() bool {
		b := InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).Body)
		r, _ := b["quantity_reserved"].(float64)
		return r == 10
	})
	EnsureStockHeld(t, f, tok, orderPath)
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.Status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.Status, r.Body)
	}
	return orderID, orderPath
}
