//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context() and every wait below is
// bounded by waitFor or a fixed settle window.
//
// arch-test:no-synctest — the proofs run the real outbox forwarder and routers against a real
// Postgres; virtual time cannot model that.
//
// arch-test:raw-sql-justified — the proofs read and age rows of three modules (batches,
// movements, orders, notes) to compare the whole world before and after a dispatch; no API shows
// the movement ledger by order, and none moves a batch expiry or a note's request time.

// Dispatch is a saga (design X4E §2, ADR 0086, which supersedes ADR 0072): the consignment note asks, Orders locks the
// order, Inventory ships the hold, and the answers settle the order and the note, each step in its own
// transaction. The proofs run the real adapters on a real Postgres and the production bus (outbox
// forwarder and router); the note's answer is awaited, never assumed.

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchevents "github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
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

type txRig struct {
	f     e2eFixture
	tid   string
	actor membership.ID
	tok   string
	stack *fulfilmentStack
	bus   *busRecorder
}

func newTxRig(t *testing.T, name string) txRig {
	t.Helper()
	return newTxRigWith(t, name, fulfilmentOptions{})
}

// newTxRigWith runs the dispatch saga's stack (the stock pair, the saga steps, the note's compensation) with the
// options a proof needs, and a recorder of the bus.
func newTxRigWith(t *testing.T, name string, opts fulfilmentOptions) txRig {
	t.Helper()
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, name)
	return newTxRigOn(t, f, reg, f.Pool, opts)
}

// newTxRigOn starts the stack on pool (a test may give it a pool of its own).
func newTxRigOn(t *testing.T, f e2eFixture, reg registeredTenant, pool *pgxpool.Pool, opts fulfilmentOptions) txRig {
	t.Helper()
	rec := &busRecorder{}
	opts.keep = orderEventStackHandler
	opts.extra = rec.handlers()
	stack := startFulfilmentStackWith(t, pool, opts)
	return txRig{f: f, tid: reg.TenantID, actor: membership.ID(reg.MembershipID), tok: reg.AccessToken, stack: stack, bus: rec}
}

// tenantCtx is the context the release subscriber's handler is called with (its unit of work
// binds the company from it).
func (r txRig) tenantCtx(t *testing.T) context.Context {
	t.Helper()
	return tenancy.WithID(t.Context(), tenancy.ID(r.tid))
}

func (r txRig) inCompany(t *testing.T, fn func(tx pgx.Tx) error) {
	t.Helper()
	if err := pg.NewTransactor(r.f.Pool).WithinTxPgxTenant(t.Context(), r.tid, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
		t.Fatalf("company statement: %v", err)
	}
}

func validBatchExpiry() time.Time {
	now := time.Now().UTC()
	return expiry.MonthEnd(now.Year(), now.Month()+6)
}

// batch adds a valid batch holding qty units and returns its id.
func (r txRig) batch(t *testing.T, productID, number string, qty int) string {
	t.Helper()
	add := invAddBatch(t, r.f, r.tok, productID, number, validBatchExpiry(), map[string]any{"initial_quantity": qty})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch %s: %d %s", number, add.status, add.body)
	}
	id, _ := invObj(t, add.body)["batch_id"].(string)
	return id
}

type readyOrder struct {
	orderID, orderPath, noteID string
	batches                    []string
}

// line is ten units of a product; the product master prices it (approvals, price integrity). sku
// names the product in the reading of the test only.
func line(productID, _ string) ordersports.QuotationLineRequest {
	return ordersports.QuotationLineRequest{ProductID: productID, Quantity: 10}
}

// readyOrder takes an order of the given lines to the point where the goods are still in the
// warehouse: confirmed and reserved (one hold per batch in batches), packed, invoiced, its
// consignment note created and pending. The order event stack reserves; nothing else runs on its own.
func (r txRig) readyOrder(t *testing.T, items []ordersports.QuotationLineRequest, batches []string) readyOrder {
	t.Helper()
	return r.orderWithNote(t, items, batches, true)
}

// orderWithNote is [readyOrder]; invoiced false stops before the invoice (the note is made by hand).
func (r txRig) orderWithNote(t *testing.T, items []ordersports.QuotationLineRequest, batches []string, invoiced bool) readyOrder {
	t.Helper()
	q := r.f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", r.tok, ordersports.CreateQuotationRequest{CustomerLeadID: r.f.leadFor(t, r.tok), Items: items})
	if q.status != http.StatusCreated {
		t.Fatalf("create quotation: %d %s", q.status, q.body)
	}
	quoteID, _ := invObj(t, q.body)["quotation_id"].(string)
	ap := r.f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quoteID+"/approve", r.tok, nil)
	if ap.status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.status, ap.body)
	}
	o := readyOrder{batches: batches}
	o.orderID, _ = invObj(t, ap.body)["order_id"].(string)
	o.orderPath = "/api/v1/orders/orders/" + o.orderID
	if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/token-payment", r.tok, ordersports.RecordTokenPaymentRequest{Method: "upi", AmountPaise: 25000, ExternalReference: "UTR-" + uuid.NewString()}); x.status != http.StatusOK {
		t.Fatalf("token payment: %d %s", x.status, x.body)
	}
	if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/confirm", r.tok, nil); x.status != http.StatusOK {
		t.Fatalf("confirm: %d %s", x.status, x.body)
	}
	waitFor(t, "the confirmed order reserves its stock", func() bool {
		n := 0
		r.inCompany(t, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `SELECT count(*) FROM inventory.stock_movements WHERE source_reference = $1 AND type = 'reservation'`, o.orderID).Scan(&n)
		})
		return n == len(batches)
	})
	if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/pack", r.tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); x.status != http.StatusOK {
		t.Fatalf("pack: %d %s", x.status, x.body)
	}
	if invoiced {
		if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/invoice", r.tok, nil); x.status != http.StatusOK {
			t.Fatalf("invoice: %d %s", x.status, x.body)
		}
		// the invoice is owed a moment later; an order cancel waits for that (409 receivable_opening before)
		waitForReceivableOpen(t, r.f, r.tok, o.orderPath)
	}
	mk := r.f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", r.tok, dispatchports.CreateConsignmentNoteRequest{OrderID: o.orderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500})
	if mk.status != http.StatusCreated {
		t.Fatalf("note: %d %s", mk.status, mk.body)
	}
	o.noteID, _ = invObj(t, mk.body)["consignment_note_id"].(string)
	return o
}

// oneLine is the common order: 10 units of one fresh product, on one fresh batch of qty units.
func (r txRig) oneLine(t *testing.T, sku string, qty int) (readyOrder, string, string) {
	t.Helper()
	productID := invCreateProduct(t, r.f, r.tok, sku, nil)
	batchID := r.batch(t, productID, "LOT-"+sku, qty)
	return r.readyOrder(t, []ordersports.QuotationLineRequest{line(productID, sku)}, []string{batchID}), productID, batchID
}

func (r txRig) dispatch(t *testing.T, noteID, docket string) httpResp {
	t.Helper()
	return r.f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+noteID+"/dispatch", r.tok, dispatchports.MarkDispatchedRequest{DocketNumber: docket})
}

// world is everything a dispatch may change in the database, as one comparable string: the
// batches' stock, the order's movements, the order and the note. What it published is seen on the
// bus (busRecorder).
func (r txRig) world(t *testing.T, o readyOrder) string {
	t.Helper()
	var b strings.Builder
	r.inCompany(t, func(tx pgx.Tx) error {
		rows, err := tx.Query(t.Context(), `SELECT quantity_on_hand, quantity_reserved, version FROM inventory.batches WHERE id::text = ANY($1) ORDER BY id`, o.batches)
		if err != nil {
			return err
		}
		for rows.Next() {
			var onHand, reserved, version int64
			if err := rows.Scan(&onHand, &reserved, &version); err != nil {
				return err
			}
			fmt.Fprintf(&b, "batch[%d/%d v%d] ", onHand, reserved, version)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		mrows, err := tx.Query(t.Context(), `SELECT type, count(*), sum(quantity) FROM inventory.stock_movements WHERE source_reference = $1 GROUP BY type ORDER BY type`, o.orderID)
		if err != nil {
			return err
		}
		for mrows.Next() {
			var typ string
			var n, sum int64
			if err := mrows.Scan(&typ, &n, &sum); err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s[%dx %d] ", typ, n, sum)
		}
		mrows.Close()
		if err := mrows.Err(); err != nil {
			return err
		}
		var state string
		var dispatched bool
		if err := tx.QueryRow(t.Context(), `SELECT state, dispatched_at IS NOT NULL FROM orders.orders WHERE id = $1`, o.orderID).Scan(&state, &dispatched); err != nil {
			return err
		}
		fmt.Fprintf(&b, "order[%s dispatched=%v] ", state, dispatched)
		var status, docket string
		if err := tx.QueryRow(t.Context(), `SELECT status, docket_number FROM dispatch.consignment_notes WHERE id = $1`, o.noteID).Scan(&status, &docket); err != nil {
			return err
		}
		fmt.Fprintf(&b, "note[%s %q] ", status, docket)
		return nil
	})
	return b.String()
}

// stockOf is a batch's on-hand and reserved units.
func (r txRig) stockOf(t *testing.T, batchID string) (onHand, reserved int64) {
	t.Helper()
	r.inCompany(t, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT quantity_on_hand, quantity_reserved FROM inventory.batches WHERE id = $1`, batchID).Scan(&onHand, &reserved)
	})
	return onHand, reserved
}

// movementsOf is the sum of an order's movement rows of one type.
func (r txRig) movementsOf(t *testing.T, orderID, typ string) (rows, sum int64) {
	t.Helper()
	r.inCompany(t, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*), COALESCE(sum(quantity), 0) FROM inventory.stock_movements WHERE source_reference = $1 AND type = $2`, orderID, typ).Scan(&rows, &sum)
	})
	return rows, sum
}

// ageBatch moves a batch's printed expiry into the past.
func (r txRig) ageBatch(t *testing.T, batchID string) {
	t.Helper()
	now := time.Now().UTC()
	r.inCompany(t, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `UPDATE inventory.batches SET expiry_date = $2 WHERE id = $1`, batchID, expiry.MonthEnd(now.Year(), now.Month()-1))
		if err == nil && tag.RowsAffected() != 1 {
			err = errors.New("the batch was not aged")
		}
		return err
	})
}

// ----- reading the saga -------------------------------------------------------------------

// note reads a consignment note over the API.
func (r txRig) note(t *testing.T, noteID string) dispatchports.ConsignmentNoteDto {
	t.Helper()
	x := r.f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+noteID, r.tok, nil)
	var n dispatchports.ConsignmentNoteDto
	if x.status != http.StatusOK || json.Unmarshal(x.body, &n) != nil {
		t.Fatalf("get note: %d %s", x.status, x.body)
	}
	return n
}

// waitNote waits for the saga to settle the note in the status and returns it.
func (r txRig) waitNote(t *testing.T, noteID, status string) dispatchports.ConsignmentNoteDto {
	t.Helper()
	var n dispatchports.ConsignmentNoteDto
	waitFor(t, "the note is "+status, func() bool {
		n = dispatchports.ConsignmentNoteDto{} // a field the answer leaves out must not keep an earlier poll's value
		x := r.f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+noteID, r.tok, nil)
		return x.status == http.StatusOK && json.Unmarshal(x.body, &n) == nil && n.Status == status
	})
	return n
}

// scalar reads one value of the company's rows.
func (r txRig) scalar(t *testing.T, query string, args ...any) string {
	t.Helper()
	var out string
	r.inCompany(t, func(tx pgx.Tx) error { return tx.QueryRow(t.Context(), query, args...).Scan(&out) })
	return out
}

func (r txRig) orderState(t *testing.T, orderID string) string {
	t.Helper()
	return r.scalar(t, `SELECT state FROM orders.orders WHERE id = $1`, orderID)
}

func (r txRig) noteStatus(t *testing.T, noteID string) string {
	t.Helper()
	return r.scalar(t, `SELECT status FROM dispatch.consignment_notes WHERE id = $1`, noteID)
}

func (r txRig) attemptOf(t *testing.T, noteID string) string {
	t.Helper()
	return r.scalar(t, `SELECT COALESCE(dispatch_attempt_id::text, '') FROM dispatch.consignment_notes WHERE id = $1`, noteID)
}

// dispatched is a dispatch that must be taken: 200 with the note as its GET shows it.
func (r txRig) dispatched(t *testing.T, noteID, docket string) dispatchports.ConsignmentNoteDto {
	t.Helper()
	x := r.dispatch(t, noteID, docket)
	var n dispatchports.ConsignmentNoteDto
	if x.status != http.StatusOK || json.Unmarshal(x.body, &n) != nil {
		t.Fatalf("dispatch: %d %s; want 200 with the note", x.status, x.body)
	}
	return n
}

// quiet is the window a negative proof gives the worker to do what must not happen: nothing is
// published, so there is no event to wait for.
func quiet(t *testing.T) {
	t.Helper()
	time.Sleep(1500 * time.Millisecond) // arch-test:wait-justified — negative proof: nothing may happen, so there is no event to wait for
}

func (r txRig) releaseHandler() inventorycommand.ReleaseOrderStockHandler {
	tx := pg.NewTransactor(r.f.Pool)
	movements := inventoryadapters.NewStockMovementRepository(r.f.Pool, tx)
	return inventorycommand.NewReleaseOrderStockHandler(tx, inventoryadapters.NewBatchRepository(r.f.Pool, tx), movements, movements,
		time.Now, func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) })
}

// release drains an order's hold the way a cancelled order does.
func (r txRig) release(t *testing.T, orderID string) {
	t.Helper()
	if _, err := r.releaseHandler().Handle(r.tenantCtx(t), inventorycommand.ReleaseOrderStockCommand{TenantID: tenant.ID(r.tid), OrderID: orderID, ActorMembershipID: r.actor, Reason: "test"}); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// reviveBatch gives a batch a valid printed expiry again.
func (r txRig) reviveBatch(t *testing.T, batchID string) {
	t.Helper()
	r.inCompany(t, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE inventory.batches SET expiry_date = $2 WHERE id = $1`, batchID, validBatchExpiry())
		return err
	})
}

// tamper adds one ledger row of the order's first reservation, with the given type and quantity.
func (r txRig) tamper(t *testing.T, orderID, typ string, qty int) {
	t.Helper()
	r.inCompany(t, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO inventory.stock_movements (id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after, reason, actor_membership_id, source_reference, occurred_at)
			SELECT gen_random_uuid(), batch_id, product_id, tenant_id, $2, $3, quantity_on_hand_after, 'test: tampered ledger', actor_membership_id, source_reference, now()
			FROM inventory.stock_movements WHERE source_reference = $1 AND type = 'reservation' LIMIT 1`, orderID, typ, qty)
		return err
	})
}

// ----- proof 1: the dispatch moves note, order and stock together -------------------------

func TestE2E_DispatchSaga_SuccessMovesNoteOrderAndStockTogether(t *testing.T) {
	r := newTxRig(t, "dsgok")
	o, _, batchID := r.oneLine(t, "SG-OK", 20)

	n := r.dispatched(t, o.noteID, "BDX-1")
	if n.Status != "dispatching" || n.DocketNumber != "BDX-1" || n.DispatchRequestedAt == nil {
		t.Fatalf("the answer: status %q docket %q requested %v; want the note dispatching", n.Status, n.DocketNumber, n.DispatchRequestedAt)
	}
	done := r.waitNote(t, o.noteID, "dispatched")
	if done.DispatchFailure != nil || done.Stalled {
		t.Fatalf("a dispatched note carries failure %v stalled %v", done.DispatchFailure, done.Stalled)
	}

	if onHand, reserved := r.stockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}
	// Two movement rows for the one batch: the hold released, the goods out.
	if n, sum := r.movementsOf(t, o.orderID, "release"); n != 1 || sum != 10 {
		t.Fatalf("release movements %d (sum %d); want 1 (10)", n, sum)
	}
	if n, sum := r.movementsOf(t, o.orderID, "outbound"); n != 1 || sum != -10 {
		t.Fatalf("outbound movements %d (sum %d); want 1 (-10)", n, sum)
	}
	first := r.world(t, o)
	if !strings.Contains(first, "order[dispatched dispatched=true]") || !strings.Contains(first, `note[dispatched "BDX-1"]`) {
		t.Fatalf("world after: %s", first)
	}
	waitFor(t, "the release, the outbound and the note's event reach the bus", func() bool {
		return r.bus.movementsOf(o.orderID, "release") == 1 && r.bus.movementsOf(o.orderID, "outbound") == 1 && r.bus.notesOf(o.noteID) == 1
	})
	attempt := r.attemptOf(t, o.noteID)
	for _, step := range []string{"ConsignmentDispatchRequestedV1", "OrderDispatchStartedV1", "OrderStockShippedV1", "OrderDispatchedV1"} {
		seen := r.bus.sagaOf(step, o.orderID)
		if len(seen) != 1 || seen[0].attemptID.String() != attempt {
			t.Fatalf("%s on the bus: %d events (%v); want one of attempt %s", step, len(seen), seen, attempt)
		}
	}

	// The same docket again is a success that moves nothing a second time; another docket is refused.
	if again := r.dispatched(t, o.noteID, "BDX-1"); again.Status != "dispatched" {
		t.Fatalf("the same docket again: %q; want the note as it is, dispatched", again.Status)
	}
	if x := r.dispatch(t, o.noteID, "OTHER-DOCKET"); x.status == http.StatusOK {
		t.Fatalf("another docket on a dispatched note was accepted: %d %s", x.status, x.body)
	}
	quiet(t)
	if second := r.world(t, o); second != first {
		t.Fatalf("a retry changed the world:\n first: %s\nsecond: %s", first, second)
	}
	if r.bus.notesOf(o.noteID) != 1 || r.bus.movementsOf(o.orderID, "outbound") != 1 {
		t.Fatalf("events on the bus: %d note, %d outbound; want one of each", r.bus.notesOf(o.noteID), r.bus.movementsOf(o.orderID, "outbound"))
	}
}

// ----- proof 2: Orders refuses ------------------------------------------------------------

func TestE2E_DispatchSaga_OrdersRefusalFailsTheNote(t *testing.T) {
	r := newTxRig(t, "dsgord")

	t.Run("an order without an invoice", func(t *testing.T) {
		// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
		productID := invCreateProduct(t, r.f, r.tok, "SG-NOINV", nil)
		batchID := r.batch(t, productID, "LOT-SG-NOINV", 20)
		o := r.orderWithNote(t, []ordersports.QuotationLineRequest{line(productID, "SG-NOINV")}, []string{batchID}, false)

		r.dispatched(t, o.noteID, "BDX-NI")
		n := r.waitNote(t, o.noteID, "dispatch_failed")
		if n.DispatchFailure == nil || n.DispatchFailure.Code != "order_not_invoiced" || n.DispatchFailure.FailedAt.IsZero() {
			t.Fatalf("failure %+v; want order_not_invoiced with its time", n.DispatchFailure)
		}
		if st := r.orderState(t, o.orderID); st != "packed" {
			t.Fatalf("the order is %q; want packed, as it was", st)
		}
		if onHand, reserved := r.stockOf(t, batchID); onHand != 20 || reserved != 10 {
			t.Fatalf("stock on hand %d reserved %d; want 20 and 10 (nothing moved)", onHand, reserved)
		}
	})

	t.Run("a cancelled order's note is failed with it and is not dispatched", func(t *testing.T) {
		// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
		c, _, cBatch := r.oneLine(t, "SG-CANC", 20)
		if x := r.f.authedJSON(t, http.MethodPost, c.orderPath+"/cancel", r.tok, ordersports.CancelOrderRequest{Reason: "changed mind", Money: "keep_as_advance"}); x.status != http.StatusOK {
			t.Fatalf("cancel: %d %s", x.status, x.body)
		}
		waitFor(t, "the cancel releases the hold", func() bool { _, reserved := r.stockOf(t, cBatch); return reserved == 0 })
		r.waitNote(t, c.noteID, "failed")
		if x := r.dispatch(t, c.noteID, "BDX-B"); x.status != http.StatusConflict {
			t.Fatalf("dispatch after cancel: %d %s; want 409", x.status, x.body)
		}
		if onHand, reserved := r.stockOf(t, cBatch); onHand != 20 || reserved != 0 {
			t.Fatalf("dispatch after cancel: on hand %d reserved %d; want 20 and 0", onHand, reserved)
		}
	})
}

// ----- proof 3: Inventory refuses and the order is given back -----------------------------

func TestE2E_DispatchSaga_InventoryRefusalReversesTheOrder(t *testing.T) {
	r := newTxRig(t, "dsginv")
	for i, c := range []struct {
		name, code string
		setup      func(t *testing.T, o readyOrder, batchID string)
	}{
		{"no hold", "order_stock_not_held", func(t *testing.T, o readyOrder, _ string) { r.release(t, o.orderID) }},
		{"an expired hold", "order_stock_expired", func(t *testing.T, _ readyOrder, batchID string) { r.ageBatch(t, batchID) }},
		{"short: 6 held of 10 confirmed", "order_stock_mismatch", func(t *testing.T, o readyOrder, _ string) { r.tamper(t, o.orderID, "release", 4) }},
		{"over: 15 held of 10 confirmed", "order_stock_mismatch", func(t *testing.T, o readyOrder, _ string) { r.tamper(t, o.orderID, "reservation", 5) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			// arch-test:serial — the scenarios share one stack and one company; each runs to completion first.
			o, _, batchID := r.oneLine(t, fmt.Sprintf("SG-INV-%d", i), 20)
			c.setup(t, o, batchID)

			r.dispatched(t, o.noteID, "BDX-INV")
			n := r.waitNote(t, o.noteID, "dispatch_failed")
			if n.DispatchFailure == nil || n.DispatchFailure.Code != c.code {
				t.Fatalf("failure %+v; want %s", n.DispatchFailure, c.code)
			}
			if st := r.orderState(t, o.orderID); st != "invoiced" {
				t.Fatalf("the order is %q; want invoiced again", st)
			}
			if rows, _ := r.movementsOf(t, o.orderID, "outbound"); rows != 0 {
				t.Fatalf("%d outbound rows; want none (nothing shipped)", rows)
			}
			if onHand, _ := r.stockOf(t, batchID); onHand != 20 {
				t.Fatalf("on hand %d; want 20", onHand)
			}
			if seen := r.bus.sagaOf("OrderStockShipRefusedV1", o.orderID); len(seen) != 1 {
				t.Fatalf("%d ship refusals on the bus; want one", len(seen))
			}
		})
	}
}

// ----- proof 4: the next attempt ----------------------------------------------------------

func TestE2E_DispatchSaga_AFailedNoteIsDispatchedOnTheNextAttempt(t *testing.T) {
	r := newTxRig(t, "dsgnext")
	o, _, batchID := r.oneLine(t, "SG-NEXT", 20)
	r.ageBatch(t, batchID)
	r.dispatched(t, o.noteID, "BDX-N1")
	r.waitNote(t, o.noteID, "dispatch_failed")
	first := r.attemptOf(t, o.noteID)

	r.reviveBatch(t, batchID)
	if n := r.dispatched(t, o.noteID, "BDX-N2"); n.Status != "dispatching" || n.DispatchFailure != nil {
		t.Fatalf("the next attempt: status %q failure %v; want dispatching with no failure shown", n.Status, n.DispatchFailure)
	}
	done := r.waitNote(t, o.noteID, "dispatched")
	if done.DocketNumber != "BDX-N2" || r.attemptOf(t, o.noteID) == first {
		t.Fatalf("docket %q, attempt %s (first %s); want the new docket and a new attempt", done.DocketNumber, r.attemptOf(t, o.noteID), first)
	}
	if onHand, reserved := r.stockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}
}

// ----- proof 5: redelivery and stale requests ---------------------------------------------

// republish puts an event on the bus again under a new message id, the way a redelivery after a lost ack does.
func republish[E messaging.OutboxEvent](t *testing.T, r txRig, topic string, e E) {
	t.Helper()
	if err := pg.NewTransactor(r.f.Pool).WithinTxPgxTenant(t.Context(), r.tid, func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, topic, uuid.MustParse(r.tid), []E{e})
	}); err != nil {
		t.Fatalf("publish %s again: %v", e.Topic(), err)
	}
}

// republishSaga delivers every saga event the bus saw for the orders again; it returns how many.
func republishSaga(t *testing.T, r txRig, orderIDs ...string) int {
	t.Helper()
	r.bus.mu.Lock()
	seen := slices.Clone(r.bus.saga)
	r.bus.mu.Unlock()
	n := 0
	for _, s := range seen {
		if !slices.Contains(orderIDs, s.orderID.String()) {
			continue
		}
		switch e := s.event.(type) {
		case dispatchevents.ConsignmentDispatchRequestedV1:
			republish(t, r, dispatchevents.Topic, e)
		case ordersevents.OrderDispatchStartedV1:
			republish(t, r, ordersevents.Topic, e)
		case ordersevents.OrderDispatchedV1:
			republish(t, r, ordersevents.Topic, e)
		case ordersevents.OrderDispatchRefusedV1:
			republish(t, r, ordersevents.Topic, e)
		case inventoryevents.OrderStockShippedV1:
			republish(t, r, inventoryevents.Topic, e)
		case inventoryevents.OrderStockShipRefusedV1:
			republish(t, r, inventoryevents.Topic, e)
		default:
			continue
		}
		n++
	}
	return n
}

func TestE2E_DispatchSaga_RedeliveredStepsActOnce(t *testing.T) {
	r := newTxRig(t, "dsgredo")
	ok, _, okBatch := r.oneLine(t, "SG-REDO-OK", 20)
	bad, _, badBatch := r.oneLine(t, "SG-REDO-BAD", 20)
	r.ageBatch(t, badBatch)
	r.dispatched(t, ok.noteID, "BDX-R1")
	r.dispatched(t, bad.noteID, "BDX-R2")
	r.waitNote(t, ok.noteID, "dispatched")
	r.waitNote(t, bad.noteID, "dispatch_failed")
	waitFor(t, "both runs reached the bus", func() bool {
		return len(r.bus.sagaOf("OrderDispatchedV1", ok.orderID)) == 1 && len(r.bus.sagaOf("OrderDispatchRefusedV1", bad.orderID)) == 1
	})
	before := r.world(t, ok) + "| " + r.world(t, bad)

	// The six steps: the request, the start, the shipment, its refusal, the order's two answers.
	if again := republishSaga(t, r, ok.orderID, bad.orderID); again < 6 {
		t.Fatalf("republished %d saga events; want at least the six steps", again)
	}
	waitFor(t, "every event is delivered a second time", func() bool {
		return len(r.bus.sagaOf("OrderDispatchStartedV1", ok.orderID)) >= 2 && len(r.bus.sagaOf("OrderStockShipRefusedV1", bad.orderID)) >= 2 &&
			len(r.bus.sagaOf("OrderDispatchedV1", ok.orderID)) >= 2 && len(r.bus.sagaOf("OrderDispatchRefusedV1", bad.orderID)) >= 2
	})
	quiet(t)
	if after := r.world(t, ok) + "| " + r.world(t, bad); after != before {
		t.Fatalf("a redelivery changed the world:\n before: %s\n  after: %s", before, after)
	}
	if onHand, reserved := r.stockOf(t, okBatch); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want one deduction", onHand, reserved)
	}
	if n, _ := r.movementsOf(t, ok.orderID, "outbound"); n != 1 {
		t.Fatalf("%d outbound rows; want 1", n)
	}
	if r.bus.notesOf(ok.noteID) != 1 {
		t.Fatalf("%d dispatched events of the note; want 1", r.bus.notesOf(ok.noteID))
	}
}

func TestE2E_DispatchSaga_AStaleRequestAfterAFailureShipsNothing(t *testing.T) {
	r := newTxRig(t, "dsgstale")
	o, _, batchID := r.oneLine(t, "SG-STALE", 20)
	r.ageBatch(t, batchID)
	r.dispatched(t, o.noteID, "BDX-S")
	r.waitNote(t, o.noteID, "dispatch_failed")
	// The batch is good again: only the ledgers stop a late copy of the failed attempt from shipping it.
	r.reviveBatch(t, batchID)
	if republishSaga(t, r, o.orderID) == 0 {
		t.Fatal("no saga event to deliver again")
	}
	quiet(t)
	if got := r.noteStatus(t, o.noteID); got != "dispatch_failed" {
		t.Fatalf("the note is %q after the stale events; want dispatch_failed", got)
	}
	if st := r.orderState(t, o.orderID); st != "invoiced" {
		t.Fatalf("the order is %q; want invoiced", st)
	}
	if rows, _ := r.movementsOf(t, o.orderID, "outbound"); rows != 0 {
		t.Fatalf("%d outbound rows; want none", rows)
	}
	if onHand, reserved := r.stockOf(t, batchID); onHand != 20 || reserved != 10 {
		t.Fatalf("stock on hand %d reserved %d; want 20 and 10", onHand, reserved)
	}
}

// ----- proof 6: callers racing ------------------------------------------------------------

func TestE2E_DispatchSaga_ConcurrentDispatchesStartOneAttempt(t *testing.T) {
	r := newTxRig(t, "dsgconc")
	for round := 0; round < 4; round++ {
		o, _, batchID := r.oneLine(t, fmt.Sprintf("SG-CONC-%d", round), 20)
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
				resp, err := r.f.tryDo(t.Context(), http.MethodPost, "/api/v1/dispatch/consignment-notes/"+o.noteID+"/dispatch", r.tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-C"}, nil)
				errs <- err
				statuses <- resp.status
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
		r.waitNote(t, o.noteID, "dispatched")
		if onHand, reserved := r.stockOf(t, batchID); onHand != 10 || reserved != 0 {
			t.Fatalf("round %d: stock on hand %d reserved %d; want 10 and 0 (one deduction)", round, onHand, reserved)
		}
		if n, _ := r.movementsOf(t, o.orderID, "outbound"); n != 1 {
			t.Fatalf("round %d: %d outbound movements; want 1", round, n)
		}
		if seen := r.bus.sagaOf("ConsignmentDispatchRequestedV1", o.orderID); len(seen) != 1 {
			t.Fatalf("round %d: %d requests on the bus; want one attempt", round, len(seen))
		}
	}
}

func TestE2E_DispatchSaga_CancelWhileDispatchingIsRefused(t *testing.T) {
	// The shipment is held back at Orders' last step, so the order stays in dispatching.
	g := newGates(orderssubscribers.HandlerOrderStockShipped)
	r := newTxRigWith(t, "dsgcancel", fulfilmentOptions{wrap: g.wrap, handlerTimeout: time.Second})
	o, _, _ := r.oneLine(t, "SG-CANCEL", 20)

	r.dispatched(t, o.noteID, "BDX-X")
	waitFor(t, "the stock is shipped and the order waits for it", func() bool {
		n, _ := r.movementsOf(t, o.orderID, "outbound")
		return n == 1 && r.orderState(t, o.orderID) == "dispatching"
	})
	if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/cancel", r.tok, ordersports.CancelOrderRequest{Reason: "too late", Money: "keep_as_advance"}); x.status != http.StatusConflict || errorCode(t, x.body) != "order_dispatch_in_progress" {
		t.Fatalf("cancel while dispatching: %d %s; want 409 order_dispatch_in_progress", x.status, x.body)
	}
	if x := r.dispatch(t, o.noteID, "ANOTHER"); x.status != http.StatusConflict || errorCode(t, x.body) != "dispatch_in_progress" {
		t.Fatalf("another docket while dispatching: %d %s; want 409 dispatch_in_progress", x.status, x.body)
	}
	g.set(true, orderssubscribers.HandlerOrderStockShipped)
	r.waitNote(t, o.noteID, "dispatched")
	if st := r.orderState(t, o.orderID); st != "dispatched" {
		t.Fatalf("the order is %q; want dispatched", st)
	}
}

func TestE2E_DispatchSaga_ACancelledOrderFailsADispatchingNote(t *testing.T) {
	// Orders has not yet taken the request when the order is cancelled.
	g := newGates(orderssubscribers.HandlerDispatchRequested)
	r := newTxRigWith(t, "dsgcancelled", fulfilmentOptions{wrap: g.wrap, handlerTimeout: time.Second})
	o, _, batchID := r.oneLine(t, "SG-CANCELLED", 20)

	r.dispatched(t, o.noteID, "BDX-Y")
	if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/cancel", r.tok, ordersports.CancelOrderRequest{Reason: "changed mind", Money: "keep_as_advance"}); x.status != http.StatusOK {
		t.Fatalf("cancel: %d %s", x.status, x.body)
	}
	r.waitNote(t, o.noteID, "failed")
	g.set(true, orderssubscribers.HandlerDispatchRequested)
	quiet(t)
	if got := r.noteStatus(t, o.noteID); got != "failed" {
		t.Fatalf("the note is %q after Orders' late refusal; want failed, as the cancellation left it", got)
	}
	if st := r.orderState(t, o.orderID); st != "cancelled" {
		t.Fatalf("the order is %q; want cancelled", st)
	}
	waitFor(t, "the cancel releases the hold", func() bool { _, reserved := r.stockOf(t, batchID); return reserved == 0 })
	if rows, _ := r.movementsOf(t, o.orderID, "outbound"); rows != 0 {
		t.Fatalf("%d outbound rows; want none", rows)
	}
}

// ----- proof 7: a stalled dispatch --------------------------------------------------------

func TestE2E_DispatchSaga_AStalledDispatchIsSentAgain(t *testing.T) {
	var swallow atomic.Bool
	swallow.Store(true)
	r := newTxRigWith(t, "dsgstall", fulfilmentOptions{wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if h.HandlerName() != orderssubscribers.HandlerDispatchRequested {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &swallow}
	}})
	o, _, _ := r.oneLine(t, "SG-STALL", 20)

	r.dispatched(t, o.noteID, "BDX-Z")
	if n := r.note(t, o.noteID); n.Status != "dispatching" || n.Stalled {
		t.Fatalf("a fresh request: status %q stalled %v; want dispatching, not stalled", n.Status, n.Stalled)
	}
	attempt := r.attemptOf(t, o.noteID)
	// No answer for longer than the bound: the note shows it, and nothing else moved.
	r.inCompany(t, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE dispatch.consignment_notes SET dispatch_requested_at = now() - interval '6 minutes' WHERE id = $1`, o.noteID)
		return err
	})
	if n := r.note(t, o.noteID); n.Status != "dispatching" || !n.Stalled {
		t.Fatalf("an unanswered request: status %q stalled %v; want dispatching and stalled", n.Status, n.Stalled)
	}

	swallow.Store(false)
	if n := r.dispatched(t, o.noteID, "BDX-Z"); n.Status != "dispatching" {
		t.Fatalf("the same docket again: %q; want dispatching", n.Status)
	}
	r.waitNote(t, o.noteID, "dispatched")
	if got := r.attemptOf(t, o.noteID); got != attempt {
		t.Fatalf("attempt %s after the resend; want the same %s", got, attempt)
	}
	if seen := r.bus.sagaOf("ConsignmentDispatchRequestedV1", o.orderID); len(seen) != 2 || seen[0].attemptID != seen[1].attemptID {
		t.Fatalf("%d requests on the bus; want the same attempt twice", len(seen))
	}
	if n, _ := r.movementsOf(t, o.orderID, "outbound"); n != 1 {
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

// TestE2E_DispatchSaga_EachStepCommitsOnItsOwnOnAOneConnectionPool drives every step of the saga by hand on a
// pool of ONE connection (the worker's bus cannot run on one: its forwarder holds the connection). A step that
// opened a transaction while another is open would wait for a second connection that does not exist, and
// would run into its deadline. The steps' own events still travel the real bus; no subscriber acts on them.
func TestE2E_DispatchSaga_EachStepCommitsOnItsOwnOnAOneConnectionPool(t *testing.T) {
	steps := []string{
		orderssubscribers.HandlerDispatchRequested, orderssubscribers.HandlerOrderStockShipped, orderssubscribers.HandlerOrderStockShipRefused,
		inventorysubscribers.HandlerOrderDispatchStarted, dispatchsubscribers.HandlerOrderDispatched, dispatchsubscribers.HandlerOrderDispatchRefused,
	}
	var idle atomic.Bool
	idle.Store(true)
	r := newTxRigWith(t, "dsgoneconn", fulfilmentOptions{wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if !slices.Contains(steps, h.HandlerName()) {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &idle}
	}})
	cfg := r.f.Pool.Config().Copy()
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
	start := orderscommand.NewStartDispatchHandler(tx, orderRepo, requests, ordersOutbox, time.Now)
	confirm := orderscommand.NewConfirmDispatchHandler(tx, orderRepo, requests, ordersOutbox, time.Now)
	reverse := orderscommand.NewReverseDispatchHandler(tx, orderRepo, requests, ordersOutbox, time.Now)
	ship := newShipHandler(one)
	notes := dispatchadapters.NewConsignmentNoteRepository(one, tx)
	request := dispatchcommand.NewRequestDispatchHandler(notes, bridges.CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(crmadapters.NewLeadDirectory(one, tx))},
		func() string { return ids.NewV7().String() }, time.Now, messaging.SagaStalled)
	complete := dispatchcommand.NewCompleteDispatchHandler(notes, time.Now)
	fail := dispatchcommand.NewFailDispatchHandler(tx, notes, dispatchadapters.NewOrderNotesLocker(one), dispatchadapters.NewOrderReopenRepository(one), time.Now)

	// run takes one dispatch through every step and returns the refusal's reason ("" when the goods shipped).
	run := func(t *testing.T, o readyOrder) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(r.tenantCtx(t), 30*time.Second)
		defer cancel()
		tid := tenant.ID(r.tid)
		// The request step too: the note read, the customer's address read and the note's own update.
		if err := request.Handle(ctx, dispatchcommand.RequestDispatchCommand{TenantID: tid, ConsignmentNoteID: consignmentnote.ID(o.noteID), DocketNumber: "BDX-1C", RequestedBy: r.actor}); err != nil {
			t.Fatalf("request (Dispatch): %v", err)
		}
		attempt := r.attemptOf(t, o.noteID)
		if err := start.Handle(ctx, orderscommand.StartDispatchCommand{TenantID: tid, AttemptID: dispatchrequest.ID(attempt), OrderID: order.ID(o.orderID), ConsignmentNoteID: o.noteID, RequestedBy: r.actor}); err != nil {
			t.Fatalf("start (Orders): %v", err)
		}
		var started ordersevents.OrderDispatchStartedV1
		waitFor(t, "Orders' start reaches the bus", func() bool {
			seen := r.bus.sagaOf("OrderDispatchStartedV1", o.orderID)
			if len(seen) == 0 {
				return false
			}
			started, _ = seen[0].event.(ordersevents.OrderDispatchStartedV1)
			return true
		})
		expected := make([]inventorycommand.ProductQuantity, 0, len(started.Items))
		for _, it := range started.Items {
			expected = append(expected, inventorycommand.ProductQuantity{ProductID: it.ProductID.String(), Quantity: it.Quantity})
		}
		if err := ship.Handle(ctx, inventorycommand.ShipOrderForDispatchCommand{TenantID: tid, RequestID: uuid.MustParse(attempt), OrderID: uuid.MustParse(o.orderID),
			ConsignmentNoteID: uuid.MustParse(o.noteID), Actor: r.actor, Expected: expected}); err != nil {
			t.Fatalf("ship (Inventory): %v", err)
		}
		var refusal string
		waitFor(t, "Inventory's answer reaches the bus", func() bool {
			if seen := r.bus.sagaOf("OrderStockShipRefusedV1", o.orderID); len(seen) > 0 {
				refusal = seen[0].event.(inventoryevents.OrderStockShipRefusedV1).Reason
				return true
			}
			return len(r.bus.sagaOf("OrderStockShippedV1", o.orderID)) > 0
		})
		if refusal == "" {
			if err := confirm.Handle(ctx, orderscommand.ConfirmDispatchCommand{TenantID: tid, AttemptID: dispatchrequest.ID(attempt)}); err != nil {
				t.Fatalf("confirm (Orders): %v", err)
			}
			if err := complete.Handle(ctx, dispatchcommand.CompleteDispatchCommand{TenantID: tid, ConsignmentNoteID: consignmentnote.ID(o.noteID), AttemptID: attempt}); err != nil {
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
		if err := fail.Handle(ctx, dispatchcommand.FailDispatchCommand{TenantID: tid, ConsignmentNoteID: consignmentnote.ID(o.noteID), AttemptID: attempt, Code: code}); err != nil {
			t.Fatalf("fail (Dispatch): %v", err)
		}
		return refusal
	}

	o, _, batchID := r.oneLine(t, "SG-ONECONN", 20)
	if refusal := run(t, o); refusal != "" {
		t.Fatalf("refused with %q; want the goods shipped", refusal)
	}
	if got := r.noteStatus(t, o.noteID); got != "dispatched" {
		t.Fatalf("the note is %q; want dispatched", got)
	}
	if st := r.orderState(t, o.orderID); st != "dispatched" {
		t.Fatalf("the order is %q; want dispatched", st)
	}
	if onHand, reserved := r.stockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}

	// The refusal path gives the connection back too.
	e, _, eBatch := r.oneLine(t, "SG-ONECONN-EXP", 20)
	r.ageBatch(t, eBatch)
	if refusal := run(t, e); refusal != "order_stock_expired" {
		t.Fatalf("refused with %q; want order_stock_expired", refusal)
	}
	if got := r.noteStatus(t, e.noteID); got != "dispatch_failed" {
		t.Fatalf("the note is %q; want dispatch_failed", got)
	}
	if st := r.orderState(t, e.orderID); st != "invoiced" {
		t.Fatalf("the order is %q; want invoiced again", st)
	}
}

// ----- proof 9: who asked travels with every step -----------------------------------------

func TestE2E_DispatchSaga_CarriesTheActorAndTheImpersonationClaim(t *testing.T) {
	r := newTxRig(t, "dsgact")
	o, _, _ := r.oneLine(t, "SG-ACT", 20)
	_, sess := r.f.openImpersonation(t, r.tid)
	claims, err := r.f.Issuer.Verify(sess.AccessToken)
	if err != nil || claims.Act == nil {
		t.Fatalf("verify session token: %v", err)
	}
	operatorID := claims.Act.Sub

	x := r.f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+o.noteID+"/dispatch", sess.AccessToken, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-ACT"})
	if x.status != http.StatusOK {
		t.Fatalf("dispatch under a session: %d %s", x.status, x.body)
	}
	r.waitNote(t, o.noteID, "dispatched")
	requester := uuid.Nil
	for _, step := range []string{"ConsignmentDispatchRequestedV1", "OrderDispatchStartedV1", "OrderStockShippedV1", "OrderDispatchedV1"} {
		seen := r.bus.sagaOf(step, o.orderID)
		if len(seen) != 1 {
			t.Fatalf("%s: %d events on the bus; want 1", step, len(seen))
		}
		if seen[0].operatorID != operatorID {
			t.Errorf("%s was delivered under operator %q; want the operator %q behind the session", step, seen[0].operatorID, operatorID)
		}
		if seen[0].membership == uuid.Nil {
			t.Errorf("%s names no member behind the work", step)
		}
		if requester == uuid.Nil {
			requester = seen[0].membership
		} else if seen[0].membership != requester {
			t.Errorf("%s names member %s; want the requester %s on every step", step, seen[0].membership, requester)
		}
	}
	// The stock the saga moved is booked to the one who asked.
	if got := r.scalar(t, `SELECT string_agg(DISTINCT actor_membership_id::text, ',') FROM inventory.stock_movements WHERE source_reference = $1 AND type IN ('release', 'outbound')`, o.orderID); got != requester.String() {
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

func (l directedLedger) ListOutstandingReservationsForOrder(ctx context.Context, tid tenant.ID, orderRef string) ([]stockmovement.OutstandingReservation, error) {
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

func (p pausingBatches) UpdateByID(ctx context.Context, tid tenant.ID, id batch.ID, fn func(*batch.Batch) (bool, error)) error {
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

func TestE2E_DispatchSaga_ConcurrentDispatchAndReleasesLeaveTheOtherOrdersHold(t *testing.T) {
	r := newTxRig(t, "dsgshare")
	release := r.releaseHandler()

	for round := 0; round < 6; round++ {
		sku := fmt.Sprintf("SG-SHARE-%d", round)
		productID := invCreateProduct(t, r.f, r.tok, sku, nil)
		batchID := r.batch(t, productID, "LOT-"+sku, 40)
		a := r.readyOrder(t, []ordersports.QuotationLineRequest{line(productID, sku)}, []string{batchID})
		b := r.readyOrder(t, []ordersports.QuotationLineRequest{line(productID, sku)}, []string{batchID})
		if _, reserved := r.stockOf(t, batchID); reserved != 20 {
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
			resp, err := r.f.tryDo(t.Context(), http.MethodPost, "/api/v1/dispatch/consignment-notes/"+a.noteID+"/dispatch", r.tok, dispatchports.MarkDispatchedRequest{DocketNumber: "BDX-S"}, nil)
			if err == nil && resp.status != http.StatusOK {
				err = fmt.Errorf("dispatch: %d %s", resp.status, resp.body)
			}
			errs <- err
		}()
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := release.Handle(r.tenantCtx(t), inventorycommand.ReleaseOrderStockCommand{TenantID: tenant.ID(r.tid), OrderID: a.orderID, ActorMembershipID: r.actor, Reason: "order cancelled"})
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
		waitFor(t, "the note is settled", func() bool {
			s := r.noteStatus(t, a.noteID)
			return s == "dispatched" || s == "dispatch_failed"
		})

		// A's hold left exactly once (one release row of 10, shipped or not), B's is intact.
		if n, sum := r.movementsOf(t, a.orderID, "release"); n != 1 || sum != 10 {
			t.Fatalf("round %d: order A: %d release rows (sum %d); want its hold drained once", round, n, sum)
		}
		if n, sum := r.movementsOf(t, b.orderID, "release"); n != 0 || sum != 0 {
			t.Fatalf("round %d: order B: %d release rows (sum %d); want none", round, n, sum)
		}
		if _, reserved := r.stockOf(t, batchID); reserved != 10 {
			t.Fatalf("round %d: reserved %d; want B's 10 intact", round, reserved)
		}
		onHand, _ := r.stockOf(t, batchID)
		outRows, _ := r.movementsOf(t, a.orderID, "outbound")
		shipped := r.noteStatus(t, a.noteID) == "dispatched"
		if shipped != (outRows == 1) || (shipped && onHand != 30) || (!shipped && onHand != 40) {
			t.Fatalf("round %d: note shipped %v, on hand %d, %d outbound rows for A", round, shipped, onHand, outRows)
		}
		if st := r.orderState(t, a.orderID); (shipped && st != "dispatched") || (!shipped && st != "invoiced") {
			t.Fatalf("round %d: order A is %q with the note shipped %v", round, st, shipped)
		}
	}
}

func TestE2E_DispatchSaga_OppositeLineOrderDoesNotDeadlock(t *testing.T) {
	// The database may hand both orders their batches in the same order, so the first look is directed:
	// ascending for one order, descending for the other. Without the id sort in the lock routine the two
	// transactions take the two locks in opposite orders and deadlock (SQLSTATE 40P01); with it they queue.
	dirs := &sync.Map{}
	var shipErrs atomic.Int32
	r := newTxRigWith(t, "dsglock", fulfilmentOptions{
		shipLedger: func(l inventorycommand.ReservationLedger) inventorycommand.ReservationLedger {
			return directedLedger{ReservationLedger: l, dir: dirs}
		},
		shipBatches: func(b batch.Repository) batch.Repository { return pausingBatches{Repository: b} },
		wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
			if h.HandlerName() != inventorysubscribers.HandlerOrderDispatchStarted {
				return h
			}
			return tapHandler{EventHandler: h, errs: &shipErrs}
		},
	})
	for round := 0; round < 3; round++ {
		skuX, skuY := fmt.Sprintf("SG-LOCK-X%d", round), fmt.Sprintf("SG-LOCK-Y%d", round)
		px, py := invCreateProduct(t, r.f, r.tok, skuX, nil), invCreateProduct(t, r.f, r.tok, skuY, nil)
		bx, by := r.batch(t, px, "LOT-"+skuX, 40), r.batch(t, py, "LOT-"+skuY, 40)
		// The same two batches, the lines in opposite order.
		first := r.readyOrder(t, []ordersports.QuotationLineRequest{line(px, skuX), line(py, skuY)}, []string{bx, by})
		second := r.readyOrder(t, []ordersports.QuotationLineRequest{line(py, skuY), line(px, skuX)}, []string{bx, by})
		dirs.Store(first.orderID, 1)
		dirs.Store(second.orderID, -1)

		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, o := range []readyOrder{first, second} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if x := r.dispatch(t, o.noteID, "BDX-L"); x.status != http.StatusOK {
					t.Errorf("round %d: dispatch: %d %s", round, x.status, x.body)
				}
			}()
		}
		close(start)
		wg.Wait()
		r.waitNote(t, first.noteID, "dispatched")
		r.waitNote(t, second.noteID, "dispatched")
		for _, b := range []string{bx, by} {
			if onHand, reserved := r.stockOf(t, b); onHand != 20 || reserved != 0 {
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

func TestE2E_DispatchSaga_ALateOrReplayedOrderPackedChangesNoStock(t *testing.T) {
	f := newE2EFixture(t)
	reg := f.registerAndLogin(t, "dispatchtx10")
	tok := reg.AccessToken
	rec := &busRecorder{}
	stack := startFulfilmentStackWith(t, f.Pool, fulfilmentOptions{extra: rec.handlers()})
	productID := invCreateProduct(t, f, tok, "TX-PACKED", nil)
	add := invAddBatch(t, f, tok, productID, "LOT-1", validBatchExpiry(), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	stock := func() (onHand, reserved float64) {
		b := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)
		onHand, _ = b["quantity_on_hand"].(float64)
		reserved, _ = b["quantity_reserved"].(float64)
		return onHand, reserved
	}
	orderID, orderPath := confirmedOrderOn(t, f, tok, productID, "TX-PACKED")
	waitFor(t, "the confirmed order reserves 10 units", func() bool { _, r := stock(); return r == 10 })

	// The pack's events are delivered late.
	stack.pause()
	if x := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); x.status != http.StatusOK {
		t.Fatalf("pack: %d %s", x.status, x.body)
	}
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("after the pack: on hand %v reserved %v; want 20 and 10", onHand, reserved)
	}
	stack.resume()
	waitFor(t, "the late pack event invoiced the order and made its note", func() bool {
		var ord ordersports.OrderDto
		if err := json.Unmarshal(f.authedJSON(t, http.MethodGet, orderPath, tok, nil).body, &ord); err != nil {
			return false
		}
		return ord.State == "invoiced"
	})
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("after the late pack event: on hand %v reserved %v; want 20 and 10", onHand, reserved)
	}

	// The same pack event delivered again.
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, ordersevents.Topic, uuid.MustParse(reg.TenantID), []ordersevents.Event{ordersevents.OrderPackedV1{
			OrderID: orderID, TenantIDClaim: uuid.MustParse(reg.TenantID), BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
			PackedAtUTC: time.Now().UTC(), PackedByMembershipID: reg.MembershipID,
		}})
	}); err != nil {
		t.Fatalf("publish the pack event again: %v", err)
	}
	waitFor(t, "the pack event is delivered twice (late, then again)", func() bool { return rec.packedOf(orderID) == 2 })
	time.Sleep(1500 * time.Millisecond) // arch-test:wait-justified — negative proof: a delivery that must not change stock has no event to wait for
	if onHand, reserved := stock(); onHand != 20 || reserved != 10 {
		t.Fatalf("after the replayed pack event: on hand %v reserved %v; want 20 and 10", onHand, reserved)
	}
	var movements int
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), reg.TenantID, func(_ context.Context, tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM inventory.stock_movements WHERE source_reference = $1 AND type IN ('release','outbound')`, orderID).Scan(&movements)
	}); err != nil {
		t.Fatalf("movements: %v", err)
	}
	if movements != 0 {
		t.Fatalf("%d release/outbound movements before any dispatch; want none", movements)
	}
}

// ----- Q8 / M8: the hold must equal what the order confirmed -----------------------------------

// dispatchRefusedWith dispatches a note over the API, expects the saga to take it (200), and waits for the note
// to fail with the code: a refusal of the order or the goods is the saga's answer, no longer the POST's.
func dispatchRefusedWith(t *testing.T, f e2eFixture, tok, noteID, docket, code string) {
	t.Helper()
	path := "/api/v1/dispatch/consignment-notes/" + noteID
	if x := f.authedJSON(t, http.MethodPost, path+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: docket}); x.status != http.StatusOK {
		t.Fatalf("dispatch: %d %s; want 200 (the saga answers the refusal)", x.status, x.body)
	}
	var n dispatchports.ConsignmentNoteDto
	waitFor(t, "the note fails with "+code, func() bool {
		return json.Unmarshal(f.authedJSON(t, http.MethodGet, path, tok, nil).body, &n) == nil && n.Status == "dispatch_failed"
	})
	if n.DispatchFailure == nil || n.DispatchFailure.Code != code {
		t.Fatalf("failure %+v; want %s", n.DispatchFailure, code)
	}
}

// failOutboxInserts installs (or removes) a trigger, as the database owner, that makes every
// insert into the shared outbox fail: a real failure of the one statement that writes the
// events of the dispatch.
func failOutboxInserts(t *testing.T, pool *pgxpool.Pool, on bool) {
	t.Helper()
	dsn, ok := ownerDSNs.Load(pool)
	if !ok {
		t.Fatal("no owner connection recorded for this fixture")
	}
	// Not cancelled: the trigger is also removed from a t.Cleanup, which runs after t.Context() is done.
	conn, err := pgx.Connect(context.WithoutCancel(t.Context()), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	stmts := []string{`DROP TRIGGER IF EXISTS lk_fail_outbox ON common.outbox`, `DROP FUNCTION IF EXISTS common.lk_fail_outbox()`}
	if on {
		stmts = []string{
			`CREATE OR REPLACE FUNCTION common.lk_fail_outbox() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected outbox failure'; END $$`,
			`CREATE TRIGGER lk_fail_outbox BEFORE INSERT ON common.outbox FOR EACH ROW EXECUTE FUNCTION common.lk_fail_outbox()`,
		}
	}
	for _, s := range stmts {
		if _, err := conn.Exec(context.WithoutCancel(t.Context()), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// ----- proof 13: Orders refuses before the cancel reaches the note ------------------------

// TestE2E_DispatchSaga_OrdersRefusesACancelledOrderBeforeTheCancelReachesTheNote holds the note's compensation
// for the cancelled order (its first delivery is dropped, the late copy comes below), so the order of events is fixed: the order is cancelled, the note is dispatched
// while still pending, Orders refuses (order_not_dispatchable) and the note ends dispatch_failed with that code.
// Only then does the cancel reach the note, which ends failed.
func TestE2E_DispatchSaga_OrdersRefusesACancelledOrderBeforeTheCancelReachesTheNote(t *testing.T) {
	var late atomic.Bool
	late.Store(true)
	r := newTxRigWith(t, "dsgcancelfirst", fulfilmentOptions{wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if h.HandlerName() != dispatchsubscribers.HandlerOrderCancelled {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &late} // the cancel is delivered late, below
	}})
	o, _, batchID := r.oneLine(t, "SG-CANCELFIRST", 20)

	if x := r.f.authedJSON(t, http.MethodPost, o.orderPath+"/cancel", r.tok, ordersports.CancelOrderRequest{Reason: "changed mind", Money: "keep_as_advance"}); x.status != http.StatusOK {
		t.Fatalf("cancel: %d %s", x.status, x.body)
	}
	if n := r.note(t, o.noteID); n.Status != "pending" {
		t.Fatalf("the note is %q; want pending (its compensation is held back)", n.Status)
	}
	r.dispatched(t, o.noteID, "BDX-CF")
	n := r.waitNote(t, o.noteID, "dispatch_failed")
	if n.DispatchFailure == nil || n.DispatchFailure.Code != "order_not_dispatchable" {
		t.Fatalf("failure %+v; want order_not_dispatchable", n.DispatchFailure)
	}
	if st := r.orderState(t, o.orderID); st != "cancelled" {
		t.Fatalf("the order is %q; want cancelled", st)
	}
	if rows, _ := r.movementsOf(t, o.orderID, "outbound"); rows != 0 {
		t.Fatalf("%d outbound rows; want none", rows)
	}

	late.Store(false)
	republish(t, r, ordersevents.Topic, ordersevents.OrderCancelledV1{OrderID: o.orderID, TenantIDClaim: uuid.MustParse(r.tid), PriorState: "invoiced", Reason: "changed mind",
		CancelledAtUTC: time.Now().UTC(), CancelledByMembership: r.actor.String()})
	if done := r.waitNote(t, o.noteID, "failed"); done.DispatchFailure != nil {
		t.Fatalf("a failed note shows the dispatch failure %+v", done.DispatchFailure)
	}
	waitFor(t, "the cancel releases the hold", func() bool { _, reserved := r.stockOf(t, batchID); return reserved == 0 })
	if onHand, _ := r.stockOf(t, batchID); onHand != 20 {
		t.Fatalf("on hand %d; want 20", onHand)
	}
}

// ----- proof 14: a fault in the pivot step commits nothing --------------------------------

// TestE2E_DispatchSaga_AFaultInTheShippingStepCommitsNothingAndTheRetryShipsOnce makes the one outbox insert of
// Inventory's shipping step fail (a real trigger), so the step's stock, ledger row and answer must all roll
// back; the note stays dispatching with nothing shipped. Once the fault is gone the same delivery ships the
// hold once and the saga settles the note.
func TestE2E_DispatchSaga_AFaultInTheShippingStepCommitsNothingAndTheRetryShipsOnce(t *testing.T) {
	var idle atomic.Bool
	idle.Store(true)
	r := newTxRigWith(t, "dsgpivot", fulfilmentOptions{wrap: func(h cqrs.EventHandler) cqrs.EventHandler {
		if h.HandlerName() != inventorysubscribers.HandlerOrderDispatchStarted {
			return h
		}
		return tapHandler{EventHandler: h, swallow: &idle} // the shipping step is called by hand below
	}})
	o, _, batchID := r.oneLine(t, "SG-PIVOT", 20)
	r.dispatched(t, o.noteID, "BDX-PV")
	attempt := r.attemptOf(t, o.noteID)
	var started ordersevents.OrderDispatchStartedV1
	waitFor(t, "Orders' start reaches the bus", func() bool {
		seen := r.bus.sagaOf("OrderDispatchStartedV1", o.orderID)
		if len(seen) == 0 {
			return false
		}
		started, _ = seen[0].event.(ordersevents.OrderDispatchStartedV1)
		return true
	})
	expected := make([]inventorycommand.ProductQuantity, 0, len(started.Items))
	for _, it := range started.Items {
		expected = append(expected, inventorycommand.ProductQuantity{ProductID: it.ProductID.String(), Quantity: it.Quantity})
	}
	cmd := inventorycommand.ShipOrderForDispatchCommand{TenantID: tenant.ID(r.tid), RequestID: uuid.MustParse(attempt), OrderID: uuid.MustParse(o.orderID),
		ConsignmentNoteID: uuid.MustParse(o.noteID), Actor: r.actor, Expected: expected}
	ship := newShipHandler(r.f.Pool)
	ctx, cancel := context.WithTimeout(r.tenantCtx(t), 30*time.Second)
	defer cancel()

	t.Cleanup(func() { failOutboxInserts(t, r.f.Pool, false) }) // first: whatever fails below, even the install, the fixture is left clean
	failOutboxInserts(t, r.f.Pool, true)
	err := ship.Handle(ctx, cmd)
	failOutboxInserts(t, r.f.Pool, false) // the fault is gone before the retry
	if err == nil {
		t.Fatal("the shipping step succeeded with its outbox failing; want the fault returned")
	}
	if onHand, reserved := r.stockOf(t, batchID); onHand != 20 || reserved != 10 {
		t.Fatalf("after the fault: stock on hand %d reserved %d; want 20 and 10", onHand, reserved)
	}
	if rel, _ := r.movementsOf(t, o.orderID, "release"); rel != 0 {
		t.Fatalf("after the fault: %d release rows; want none", rel)
	}
	if out, _ := r.movementsOf(t, o.orderID, "outbound"); out != 0 {
		t.Fatalf("after the fault: %d outbound rows; want none", out)
	}
	if got := r.scalar(t, `SELECT count(*)::text FROM inventory.stock_requests WHERE id = $1`, attempt); got != "0" {
		t.Fatalf("after the fault: %s ledger rows; want none (the request was not decided)", got)
	}
	quiet(t)
	if len(r.bus.sagaOf("OrderStockShippedV1", o.orderID)) != 0 || len(r.bus.sagaOf("OrderStockShipRefusedV1", o.orderID)) != 0 {
		t.Fatal("after the fault: an answer reached the bus")
	}
	if got := r.noteStatus(t, o.noteID); got != "dispatching" {
		t.Fatalf("after the fault: the note is %q; want dispatching", got)
	}

	// The delivery is retried: the hold ships once and the saga settles.
	if err := ship.Handle(ctx, cmd); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	r.waitNote(t, o.noteID, "dispatched")
	if onHand, reserved := r.stockOf(t, batchID); onHand != 10 || reserved != 0 {
		t.Fatalf("after the retry: stock on hand %d reserved %d; want 10 and 0", onHand, reserved)
	}
	if out, _ := r.movementsOf(t, o.orderID, "outbound"); out != 1 {
		t.Fatalf("after the retry: %d outbound rows; want 1", out)
	}
	if rel, _ := r.movementsOf(t, o.orderID, "release"); rel != 1 {
		t.Fatalf("after the retry: %d release rows; want 1", rel)
	}
	if got := len(r.bus.sagaOf("OrderStockShippedV1", o.orderID)); got != 1 {
		t.Fatalf("after the retry: %d OrderStockShippedV1 published; want exactly 1", got)
	}
}
