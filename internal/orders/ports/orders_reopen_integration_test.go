//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers against a real Postgres; virtual time
// cannot model that.

// Apply credit plan 2 T8: an order sent back to quotation releases its stock and withdraws its note by saga. The order
// publishes orders.order_reopened.v1; Inventory releases the hold in its own schema and answers
// inventory.order_stock_released.v1; Dispatch withdraws a packed order's note in its own. The order waits for the stock
// answer before it may be confirmed again. No route sends an order back to quotation until Task 9's receipt cancel, so
// the reopen runs through the command that cancel will call.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	dispatchdb "github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/dispatchtest"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// reopenHTTP is one company's order of 10 units of a product on a batch of 100, paid by receipt tokens, on the order
// event stack (plus the pack's note when notes is set).
type reopenHTTP struct {
	hosttest.TokenOrder
	r       hosttest.TxRig
	batchID string
	product string
}

func newReopenHTTP(t *testing.T, name string, notes bool) reopenHTTP {
	t.Helper()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	keep := hosttest.OrderEventStackHandler
	if notes {
		keep = func(h string) bool {
			return hosttest.OrderEventStackHandler(h) || h == dispatchsubscribers.HandlerCreateConsignmentNote
		}
	}
	stack := hosttest.StartFulfilmentStackWith(t, f.Pool, hosttest.FulfilmentOptions{Keep: keep})
	owner := f.RegisterAndLogin(t, name)
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	product := hosttest.InvCreateProduct(t, f, owner.AccessToken, "RO-"+name, nil)
	add := hosttest.InvAddBatch(t, f, owner.AccessToken, product, "LOT-"+name, hosttest.ValidBatchExpiry(), map[string]any{"initial_quantity": 100})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	q := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken, ordersports.CreateQuotationRequest{
		CustomerLeadID: lead, Items: []ordersports.QuotationLineRequest{hosttest.Line(product, "")}})
	if q.Status != http.StatusCreated {
		t.Fatalf("create quotation: %d %s", q.Status, q.Body)
	}
	quoteID, _ := hosttest.InvObj(t, q.Body)["quotation_id"].(string)
	ap := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quoteID+"/approve", owner.AccessToken, nil)
	if ap.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.Status, ap.Body)
	}
	orderID, _ := hosttest.InvObj(t, ap.Body)["order_id"].(string)
	return reopenHTTP{
		TokenOrder: hosttest.TokenOrder{F: f, Owner: owner, Lead: lead, OrderID: orderID, Path: "/api/v1/orders/orders/" + orderID},
		r:          hosttest.TxRig{F: f, Tid: owner.TenantID, Actor: memberid.ID(owner.MembershipID), Tok: owner.AccessToken, Stack: stack},
		batchID:    batchID, product: product,
	}
}

// payAndConfirm records a token receipt, waits for the order to take it, confirms and waits for the n-th reservation.
func (o reopenHTTP) payAndConfirm(t *testing.T, n int64) order.TokenRef {
	t.Helper()
	res := o.RecordToken(t, 30_000)
	hosttest.WaitFor(t, "the order takes the receipt as its token", func() bool { return o.Read(t).State == "token_paid" })
	o.Post(t, "confirm", nil)
	hosttest.WaitFor(t, "the confirmed order reserves its stock", func() bool {
		rows, _ := o.r.MovementsOf(t, o.OrderID, "reservation")
		_, reserved := o.r.StockOf(t, o.batchID)
		return rows == n && reserved == 10
	})
	return order.TokenRef{Kind: order.TokenReceipt, ID: res.ReceiptID.String()}
}

// reopen sends the order back to quotation the way a person does: the token receipt is cancelled with the choice
// back_to_quotation (Task 9), and the order's step of the cancel moves the order.
func (o reopenHTTP) reopen(t *testing.T, token order.TokenRef) {
	t.Helper()
	r := o.F.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+token.ID+"/cancellations", o.Owner.AccessToken,
		ordersports.CancelReceiptRequest{Reason: "the cheque came back", Order: "back_to_quotation"})
	if r.Status != http.StatusOK {
		t.Fatalf("cancel the token receipt: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the order goes back to quotation", func() bool { return o.Read(t).State == "quotation_approved" })
}

// reservationRequest is the order's current stock reservation request id.
func (o reopenHTTP) reservationRequest(t *testing.T) (id string) {
	t.Helper()
	o.r.InCompany(t, func(tx pgx.Tx) (err error) {
		id, err = orderstest.ReservationRequestID(t.Context(), tx, o.OrderID)
		return err
	})
	return id
}

// noteOfOrder is the order's consignment note; found is false while there is none.
func (o reopenHTTP) noteOfOrder(t *testing.T) (n dispatchdb.DispatchConsignmentNote, found bool) {
	t.Helper()
	o.r.InCompany(t, func(tx pgx.Tx) (err error) {
		n, found, err = dispatchtest.NoteOfOrder(t.Context(), tx, o.OrderID)
		return err
	})
	return n, found
}

// released waits for Inventory's release and the order's answer: nothing held, and the order no longer waiting.
func (o reopenHTTP) released(t *testing.T) {
	t.Helper()
	hosttest.WaitFor(t, "the stock is released and the order may be confirmed again", func() bool {
		_, reserved := o.r.StockOf(t, o.batchID)
		dto := o.Read(t)
		return reserved == 0 && dto.State == "quotation_approved" && dto.StockRelease == nil
	})
}

// A confirmed order sent back to quotation releases its stock by saga and, once the release is answered, reserves again
// on its reconfirm (a new reservation request); the first confirm replayed afterwards reserves nothing.
func TestHTTP_ReopenedOrderReservesAgainOnReconfirm(t *testing.T) {
	t.Parallel()
	o := newReopenHTTP(t, "reopen-reserve", false)
	token := o.payAndConfirm(t, 1)
	first := o.reservationRequest(t)

	o.reopen(t, token)
	o.released(t)
	if rows, sum := o.r.MovementsOf(t, o.OrderID, "release"); rows != 1 || sum != 10 {
		t.Fatalf("release movements: %d rows, %d units; want one of 10", rows, sum)
	}

	o.payAndConfirm(t, 2)
	second := o.reservationRequest(t)
	if second == first {
		t.Fatalf("the reconfirm reserved under the first request %s", first)
	}

	// the first confirm, delivered again
	hosttest.Republish(t, o.r, ordersevents.Topic, ordersevents.OrderConfirmedV1{
		OrderID: o.OrderID, TenantIDClaim: uuid.MustParse(o.Owner.TenantID), CustomerLeadID: o.Lead,
		Items: []ordersevents.OrderLineItem{{ProductID: o.product, SKU: "RO-reopen-reserve", Quantity: 10}}, ConfirmedAtUTC: time.Now().UTC(),
		ConfirmedByMembershipID: o.Owner.MembershipID, ReservationRequestID: first,
	})
	hosttest.Quiet(t)
	if rows, _ := o.r.MovementsOf(t, o.OrderID, "reservation"); rows != 2 {
		t.Fatalf("after the first confirm replayed: %d reservation movements, want 2", rows)
	}
	if _, reserved := o.r.StockOf(t, o.batchID); reserved != 10 {
		t.Fatalf("after the first confirm replayed: %d reserved, want 10", reserved)
	}
}

// A packed order sent back to quotation withdraws its note; packed again with another carrier, the same note is pending
// with the new carrier: one note for the order.
func TestHTTP_ReopenedPackedOrderRepacksItsNote(t *testing.T) {
	t.Parallel()
	o := newReopenHTTP(t, "reopen-repack", true)
	token := o.payAndConfirm(t, 1)
	hosttest.EnsureStockHeld(t, o.F, o.Owner.AccessToken, o.Path)
	o.Post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	note := func() (status, carrier string) {
		n, _ := o.noteOfOrder(t)
		return n.Status, n.CarrierName
	}
	hosttest.WaitFor(t, "the pack makes the order's note", func() bool { s, _ := note(); return s == "pending" })

	o.reopen(t, token)
	hosttest.WaitFor(t, "the reopen withdraws the note", func() bool { s, _ := note(); return s == "withdrawn" })
	o.released(t)

	o.payAndConfirm(t, 2)
	hosttest.EnsureStockHeld(t, o.F, o.Owner.AccessToken, o.Path)
	o.Post(t, "pack", ordersports.PackOrderRequest{CarrierName: "Delhivery", BoxCount: 2, WeightGrams: 300})
	hosttest.WaitFor(t, "the repack makes the note pending with its carrier", func() bool {
		s, c := note()
		return s == "pending" && c == "Delhivery"
	})
	// the order's note is unique (GetConsignmentNoteByOrderID answers one row), and it is no longer withdrawn
	n, found := o.noteOfOrder(t)
	if !found {
		t.Fatal("no note for the order, want one")
	}
	if n.WithdrawnAt.Valid {
		t.Fatalf("the repacked note still names its withdrawal: %v", n.WithdrawnAt.Time)
	}
}
