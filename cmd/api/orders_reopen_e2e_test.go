//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:raw-sql-justified — the order's reservation request id is on no route (it is a saga key), and the note's
// carrier, withdrawal and count per order are read straight from dispatch.consignment_notes, as the dispatch saga's
// proofs read their rows (txRig.scalar).
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers against a real Postgres; virtual time
// cannot model that.

// Apply credit plan 2 T8: an order sent back to quotation releases its stock and withdraws its note by saga. The order
// publishes orders.order_reopened.v1; Inventory releases the hold in its own schema and answers
// inventory.order_stock_released.v1; Dispatch withdraws a packed order's note in its own. The order waits for the stock
// answer before it may be confirmed again. No route sends an order back to quotation until Task 9's receipt cancel, so
// the reopen runs through the command that cancel will call.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// reopenE2E is one company's order of 10 units of a product on a batch of 100, paid by receipt tokens, on the order
// event stack (plus the pack's note when notes is set).
type reopenE2E struct {
	tokenOrder
	r       txRig
	batchID string
	product string
}

func newReopenE2E(t *testing.T, name string, notes bool) reopenE2E {
	t.Helper()
	f := newE2EFixtureAt(t, time.Now)
	keep := orderEventStackHandler
	if notes {
		keep = func(h string) bool {
			return orderEventStackHandler(h) || h == dispatchsubscribers.HandlerCreateConsignmentNote
		}
	}
	stack := startFulfilmentStackWith(t, f.Pool, fulfilmentOptions{keep: keep})
	owner := f.registerAndLogin(t, name)
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	product := invCreateProduct(t, f, owner.AccessToken, "RO-"+name, nil)
	add := invAddBatch(t, f, owner.AccessToken, product, "LOT-"+name, validBatchExpiry(), map[string]any{"initial_quantity": 100})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	q := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken, ordersports.CreateQuotationRequest{
		CustomerLeadID: lead, Items: []ordersports.QuotationLineRequest{line(product, "")}})
	if q.status != http.StatusCreated {
		t.Fatalf("create quotation: %d %s", q.status, q.body)
	}
	quoteID, _ := invObj(t, q.body)["quotation_id"].(string)
	ap := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quoteID+"/approve", owner.AccessToken, nil)
	if ap.status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.status, ap.body)
	}
	orderID, _ := invObj(t, ap.body)["order_id"].(string)
	return reopenE2E{
		tokenOrder: tokenOrder{f: f, owner: owner, lead: lead, orderID: orderID, path: "/api/v1/orders/orders/" + orderID},
		r:          txRig{f: f, tid: owner.TenantID, actor: membership.ID(owner.MembershipID), tok: owner.AccessToken, stack: stack},
		batchID:    batchID, product: product,
	}
}

// payAndConfirm records a token receipt, waits for the order to take it, confirms and waits for the n-th reservation.
func (o reopenE2E) payAndConfirm(t *testing.T, n int64) order.TokenRef {
	t.Helper()
	res := o.recordToken(t, 30_000)
	waitFor(t, "the order takes the receipt as its token", func() bool { return o.read(t).State == "token_paid" })
	o.post(t, "confirm", nil)
	waitFor(t, "the confirmed order reserves its stock", func() bool {
		rows, _ := o.r.movementsOf(t, o.orderID, "reservation")
		_, reserved := o.r.stockOf(t, o.batchID)
		return rows == n && reserved == 10
	})
	return order.TokenRef{Kind: order.TokenReceipt, ID: res.ReceiptID.String()}
}

// reopen sends the order back to quotation on token, through the command Task 9's receipt cancel calls.
func (o reopenE2E) reopen(t *testing.T, token order.TokenRef) {
	t.Helper()
	moved, err := orderscommand.NewReturnToQuotationHandler(ordersadapters.NewOrderRepository(o.f.Pool, pg.NewTransactor(o.f.Pool)), time.Now,
		func() string { return ids.NewV7().String() }).Handle(tenancy.WithID(t.Context(), tenancy.ID(o.owner.TenantID)), orderscommand.ReturnToQuotationCommand{
		TenantID: tenant.ID(o.owner.TenantID), OrderID: order.ID(o.orderID), Token: token, By: membership.ID(o.owner.MembershipID)})
	if err != nil || !moved {
		t.Fatalf("return to quotation: moved %v, %v", moved, err)
	}
}

// released waits for Inventory's release and the order's answer: nothing held, and the order no longer waiting.
func (o reopenE2E) released(t *testing.T) {
	t.Helper()
	waitFor(t, "the stock is released and the order may be confirmed again", func() bool {
		_, reserved := o.r.stockOf(t, o.batchID)
		dto := o.read(t)
		return reserved == 0 && dto.State == "quotation_approved" && dto.StockRelease == nil
	})
}

// A confirmed order sent back to quotation releases its stock by saga and, once the release is answered, reserves again
// on its reconfirm (a new reservation request); the first confirm replayed afterwards reserves nothing.
func TestE2E_ReopenedOrderReservesAgainOnReconfirm(t *testing.T) {
	o := newReopenE2E(t, "reopen-reserve", false)
	token := o.payAndConfirm(t, 1)
	first := o.r.scalar(t, `SELECT reservation_request_id::text FROM orders.orders WHERE id = $1`, o.orderID)

	o.reopen(t, token)
	o.released(t)
	if rows, sum := o.r.movementsOf(t, o.orderID, "release"); rows != 1 || sum != 10 {
		t.Fatalf("release movements: %d rows, %d units; want one of 10", rows, sum)
	}

	o.payAndConfirm(t, 2)
	second := o.r.scalar(t, `SELECT reservation_request_id::text FROM orders.orders WHERE id = $1`, o.orderID)
	if second == first {
		t.Fatalf("the reconfirm reserved under the first request %s", first)
	}

	// the first confirm, delivered again
	republish(t, o.r, ordersevents.Topic, ordersevents.OrderConfirmedV1{
		OrderID: o.orderID, TenantIDClaim: uuid.MustParse(o.owner.TenantID), CustomerLeadID: o.lead,
		Items: []ordersevents.OrderLineItem{{ProductID: o.product, SKU: "RO-reopen-reserve", Quantity: 10}}, ConfirmedAtUTC: time.Now().UTC(),
		ConfirmedByMembershipID: o.owner.MembershipID, ReservationRequestID: first,
	})
	quiet(t)
	if rows, _ := o.r.movementsOf(t, o.orderID, "reservation"); rows != 2 {
		t.Fatalf("after the first confirm replayed: %d reservation movements, want 2", rows)
	}
	if _, reserved := o.r.stockOf(t, o.batchID); reserved != 10 {
		t.Fatalf("after the first confirm replayed: %d reserved, want 10", reserved)
	}
}

// A packed order sent back to quotation withdraws its note; packed again with another carrier, the same note is pending
// with the new carrier: one note for the order.
func TestE2E_ReopenedPackedOrderRepacksItsNote(t *testing.T) {
	o := newReopenE2E(t, "reopen-repack", true)
	token := o.payAndConfirm(t, 1)
	o.post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	note := func() (status, carrier string) {
		return o.r.scalar(t, `SELECT COALESCE(max(status), '') FROM dispatch.consignment_notes WHERE order_id = $1`, o.orderID),
			o.r.scalar(t, `SELECT COALESCE(max(carrier_name), '') FROM dispatch.consignment_notes WHERE order_id = $1`, o.orderID)
	}
	waitFor(t, "the pack makes the order's note", func() bool { s, _ := note(); return s == "pending" })

	o.reopen(t, token)
	waitFor(t, "the reopen withdraws the note", func() bool { s, _ := note(); return s == "withdrawn" })
	o.released(t)

	o.payAndConfirm(t, 2)
	o.post(t, "pack", ordersports.PackOrderRequest{CarrierName: "Delhivery", BoxCount: 2, WeightGrams: 300})
	waitFor(t, "the repack makes the note pending with its carrier", func() bool {
		s, c := note()
		return s == "pending" && c == "Delhivery"
	})
	if n := o.r.scalar(t, `SELECT count(*)::text FROM dispatch.consignment_notes WHERE order_id = $1`, o.orderID); n != "1" {
		t.Fatalf("%s notes for the order, want one", n)
	}
	if got := o.r.scalar(t, `SELECT (withdrawn_at IS NULL)::text FROM dispatch.consignment_notes WHERE order_id = $1`, o.orderID); got != "true" {
		t.Fatalf("the repacked note still names its withdrawal: %s", got)
	}
}
