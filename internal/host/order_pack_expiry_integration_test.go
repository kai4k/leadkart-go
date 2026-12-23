//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(), and
// every wait below is bounded by waitFor or a fixed settle window.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers
// against a real Postgres; virtual time cannot model that.

// Review G2b R1: an order that holds stock past its printed expiry must not be
// packed, invoiced or dispatched. The Inventory consume refused the shipment but
// the invoice and the consignment note ran anyway, so the goods left on paper and
// the books said they had not. The pack is now refused up front.

package host_test

import (
	"context"
	"encoding/json"
	"errors"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/dispatchtest"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

func TestHTTP_Orders_AnOrderHoldingExpiredStockCannotBePackedInvoicedOrDispatched(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "packexpired")
	tok := reg.AccessToken
	// The tables are row-level secured: direct statements run as the company.
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(reg.TenantID), func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	productID := hosttest.InvCreateProduct(t, f, tok, "PACK-EXP", nil)
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, tok, productID, "LOT-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	hosttest.StartFulfilmentStack(t, f.Pool)

	// Quote, approve, token payment, confirm: the confirm event reserves 10 of the 20.
	orderID, orderPath := hosttest.ConfirmedOrderOn(t, f, tok, productID, "PACK-EXP")
	stock := func() (onHand, reserved float64) {
		b := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).Body)
		onHand, _ = b["quantity_on_hand"].(float64)
		reserved, _ = b["quantity_reserved"].(float64)
		return onHand, reserved
	}
	hosttest.WaitFor(t, "the confirmed order reserves 10 units", func() bool { _, r := stock(); return r == 10 })

	// The batch's printed month passes while the units sit reserved.
	last := expiry.MonthEnd(now.Year(), now.Month()-1)
	inCompany(func(tx pgx.Tx) error { return inventorytest.SetBatchExpiry(t.Context(), tx, batchID, last) })

	hosttest.EnsureStockHeld(t, f, tok, orderPath)
	pack := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500})
	if pack.Status != http.StatusConflict || hosttest.ErrorCode(t, pack.Body) != "order_stock_expired" {
		t.Fatalf("pack: %d %s; want 409 order_stock_expired", pack.Status, pack.Body)
	}

	// Give the worker every chance to run what a packed order would have started.
	time.Sleep(2 * time.Second) // arch-test:wait-justified — negative proof: nothing may happen, so there is no event to poll for; measured window for forwarder + router
	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil).Body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ord.State != "confirmed" || ord.InvoiceID != "" {
		t.Fatalf("order state=%q invoice=%q; want confirmed with no invoice", ord.State, ord.InvoiceID)
	}
	if r := f.AuthedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil); r.Status != http.StatusNotFound {
		t.Fatalf("invoice read: %d %s; want 404", r.Status, r.Body)
	}
	var noteFound bool
	inCompany(func(tx pgx.Tx) (err error) {
		_, noteFound, err = dispatchtest.NoteOfOrder(t.Context(), tx, orderID)
		return err
	})
	if noteFound {
		t.Fatal("a consignment note exists; want none")
	}
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("stock on hand %v reserved %v; want 20 and 10, untouched", onHand, reserved)
	}

	// Review G2d B1: a note made by hand for this order cannot be dispatched either: the
	// order has no invoice, and the invoice is refused on expired stock.
	mk := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500,
	})
	if mk.Status != http.StatusCreated {
		t.Fatalf("manual note: %d %s", mk.Status, mk.Body)
	}
	noteID, _ := hosttest.InvObj(t, mk.Body)["consignment_note_id"].(string)
	hosttest.DispatchRefusedWith(t, f, tok, noteID, "BDX-1", "order_not_invoiced")

	// The order is not stuck: it can still be cancelled.
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "stock expired", Money: "keep_as_advance"}); r.Status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.Status, r.Body)
	}
}

// Review G2c B1: the guard at the pack is not the last word. An order packed in time has
// its invoice and consignment events delivered later; when the printed month ends in
// between, the invoice must still be refused. The events here sit in the outbox while the
// month ends, and the bus is the production one. The order stays packed and can be cancelled;
// the refused events wait in the dead letters for a person.
func TestHTTP_Orders_AnInvoiceEventArrivingAfterTheExpiryIssuesNoInvoice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "invlate")
	tok := reg.AccessToken
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(reg.TenantID), func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	productID := hosttest.InvCreateProduct(t, f, tok, "INV-LATE", nil)
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, tok, productID, "LOT-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	stack := hosttest.StartFulfilmentStack(t, f.Pool)

	orderID, orderPath := hosttest.ConfirmedOrderOn(t, f, tok, productID, "INV-LATE")
	stock := func() (onHand, reserved float64) {
		b := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).Body)
		onHand, _ = b["quantity_on_hand"].(float64)
		reserved, _ = b["quantity_reserved"].(float64)
		return onHand, reserved
	}
	hosttest.WaitFor(t, "the confirmed order reserves 10 units", func() bool { _, r := stock(); return r == 10 })

	// The pack is valid today, but its events are not delivered: the forwarder is stopped.
	hosttest.EnsureStockHeld(t, f, tok, orderPath)
	stack.Pause()
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.Status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.Status, r.Body)
	}
	// The printed month ends, then the events arrive.
	last := expiry.MonthEnd(now.Year(), now.Month()-1)
	inCompany(func(tx pgx.Tx) error { return inventorytest.SetBatchExpiry(t.Context(), tx, batchID, last) })
	stack.Resume()

	hosttest.WaitFor(t, "the auto-invoice is refused and dead-lettered", func() bool {
		return messagingtest.DeadLetterCount(t.Context(), t, f.Pool, orderssubscribers.HandlerAutoInvoice) == 1
	})
	time.Sleep(time.Second) // arch-test:wait-justified — negative proof: the remaining consumers have nothing to signal when they do nothing

	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil).Body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ord.State != "packed" || ord.InvoiceID != "" {
		t.Fatalf("order state=%q invoice=%q; want packed with no invoice", ord.State, ord.InvoiceID)
	}
	if r := f.AuthedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil); r.Status != http.StatusNotFound {
		t.Fatalf("invoice read: %d %s; want 404", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "order_stock_expired" {
		t.Fatalf("manual invoice: %d %s; want 409 order_stock_expired", r.Status, r.Body)
	}
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("stock on hand %v reserved %v; want 20 and 10, untouched", onHand, reserved)
	}
	// Review G2d B1: the pending note the late pack event created cannot leave the building.
	var noteID string
	inCompany(func(tx pgx.Tx) error {
		n, found, err := dispatchtest.NoteOfOrder(t.Context(), tx, orderID)
		if err == nil && !found {
			err = errors.New("the late pack event made no note")
		}
		noteID = uuid.UUID(n.ID.Bytes).String()
		return err
	})
	hosttest.DispatchRefusedWith(t, f, tok, noteID, "BDX-1", "order_not_invoiced")
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "stock expired", Money: "keep_as_advance"}); r.Status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.Status, r.Body)
	}
}

// Review G2d B2: the expiry check and the invoice commit are one decision. An invoice that
// has passed the check and then waits on the order's row lock must be judged again when it
// gets the lock: the printed month can end while it waits, and an invoice must not commit
// on expired stock. Here the manual invoice waits behind a held lock on the order row, the
// month ends, the lock is released, and the invoice is refused.
func TestHTTP_Orders_AnInvoiceWaitingOnTheOrderLockIsJudgedAfterTheLock(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "invlock")
	tok := reg.AccessToken
	inCompany := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(reg.TenantID), func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
			t.Fatalf("company statement: %v", err)
		}
	}
	productID := hosttest.InvCreateProduct(t, f, tok, "INV-LOCK", nil)
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, tok, productID, "LOT-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	stack := hosttest.StartFulfilmentStack(t, f.Pool)
	orderID, orderPath := hosttest.ConfirmedOrderOn(t, f, tok, productID, "INV-LOCK")
	hosttest.WaitFor(t, "the confirmed order reserves 10 units", func() bool {
		b := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).Body)
		r, _ := b["quantity_reserved"].(float64)
		return r == 10
	})
	hosttest.EnsureStockHeld(t, f, tok, orderPath)
	stack.Pause() // nothing invoices on its own: the manual route is the one under test
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); r.Status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.Status, r.Body)
	}

	// Hold the order row's lock.
	locked := make(chan struct{})
	release := make(chan struct{})
	held := make(chan struct{})
	go func() {
		defer close(held)
		_ = pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(reg.TenantID), func(_ context.Context, tx pgx.Tx) error { // arch-test:ignore-err — a failure shows as the timeout below
			if err := orderstest.LockOrder(t.Context(), tx, orderID); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	// The invoice starts now and waits on the lock.
	invoiced := make(chan hosttest.HttpResp, 1)
	go func() { invoiced <- f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil) }()
	hosttest.WaitFor(t, "the invoice waits on the order lock", func() bool {
		var n int64
		inCompany(func(tx pgx.Tx) (err error) {
			n, err = tsdb.New(tx).CountAnyLockWaiters(t.Context())
			return err
		})
		return n > 0
	})

	// The printed month ends while it waits; then the lock is released.
	last := expiry.MonthEnd(now.Year(), now.Month()-1)
	inCompany(func(tx pgx.Tx) error { return inventorytest.SetBatchExpiry(t.Context(), tx, batchID, last) })
	close(release)
	<-held

	r := <-invoiced
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "order_stock_expired" {
		t.Fatalf("invoice that waited on the lock: %d %s; want 409 order_stock_expired", r.Status, r.Body)
	}
	var ord ordersports.OrderDto
	if err := json.Unmarshal(f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil).Body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ord.State != "packed" || ord.InvoiceID != "" {
		t.Fatalf("order state=%q invoice=%q; want packed with no invoice", ord.State, ord.InvoiceID)
	}
}
