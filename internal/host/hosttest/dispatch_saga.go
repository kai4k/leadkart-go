//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	dispatchdb "github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/dispatchtest"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/inventorytest"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

type TxRig struct {
	F     HTTPFixture
	Tid   string
	Actor memberid.ID
	Tok   string
	Stack *fulfilmentStack
	Bus   *BusRecorder
}

func NewTxRig(t *testing.T, name string) TxRig {
	t.Helper()
	return NewTxRigWith(t, name, FulfilmentOptions{})
}

// newTxRigWith runs the dispatch saga's stack (the stock pair, the saga steps, the note's compensation) with the
// options a proof needs, and a recorder of the bus.
func NewTxRigWith(t *testing.T, name string, opts FulfilmentOptions) TxRig {
	t.Helper()
	f := NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, name)
	return newTxRigOn(t, f, reg, f.Pool, opts)
}

// NewTxRigAt runs the same stack on a fixture the test composed (the documents tests add their module).
func NewTxRigAt(t *testing.T, f HTTPFixture, name string) TxRig {
	t.Helper()
	return newTxRigOn(t, f, f.RegisterAndLogin(t, name), f.Pool, FulfilmentOptions{})
}

// newTxRigOn starts the stack on pool (a test may give it a pool of its own).
func newTxRigOn(t *testing.T, f HTTPFixture, reg RegisteredTenant, pool *pgxpool.Pool, opts FulfilmentOptions) TxRig {
	t.Helper()
	rec := &BusRecorder{}
	opts.Keep = OrderEventStackHandler
	opts.Extra = rec.Handlers()
	stack := StartFulfilmentStackWith(t, pool, opts)
	return TxRig{F: f, Tid: reg.TenantID, Actor: memberid.ID(reg.MembershipID), Tok: reg.AccessToken, Stack: stack, Bus: rec}
}

// tenantCtx is the context the release subscriber's handler is called with (its unit of work
// binds the company from it).
func (r TxRig) TenantCtx(t *testing.T) context.Context {
	t.Helper()
	return tenancy.WithID(t.Context(), tenancy.ID(r.Tid))
}

func (r TxRig) InCompany(t *testing.T, fn func(tx pgx.Tx) error) {
	t.Helper()
	if err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Tid), func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
		t.Fatalf("company statement: %v", err)
	}
}

func ValidBatchExpiry() time.Time {
	now := time.Now().UTC()
	return expiry.MonthEnd(now.Year(), now.Month()+6)
}

// batch adds a valid batch holding qty units and returns its id.
func (r TxRig) Batch(t *testing.T, productID, number string, qty int) string {
	t.Helper()
	add := InvAddBatch(t, r.F, r.Tok, productID, number, ValidBatchExpiry(), map[string]any{"initial_quantity": qty})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch %s: %d %s", number, add.Status, add.Body)
	}
	id, _ := InvObj(t, add.Body)["batch_id"].(string)
	return id
}

type ReadyOrder struct {
	OrderID, OrderPath, NoteID string
	batches                    []string
}

// line is ten units of a product; the product master prices it (approvals, price integrity). sku
// names the product in the reading of the test only.
func Line(productID, _ string) ordersports.QuotationLineRequest {
	return ordersports.QuotationLineRequest{ProductID: productID, Quantity: 10}
}

// readyOrder takes an order of the given lines to the point where the goods are still in the
// warehouse: confirmed and reserved (one hold per batch in batches), packed, invoiced, its
// consignment note created and pending. The order event stack reserves; nothing else runs on its own.
func (r TxRig) ReadyOrder(t *testing.T, items []ordersports.QuotationLineRequest, batches []string) ReadyOrder {
	t.Helper()
	return r.OrderWithNote(t, items, batches, true)
}

// orderWithNote is [readyOrder]; invoiced false stops before the invoice (the note is made by hand).
func (r TxRig) OrderWithNote(t *testing.T, items []ordersports.QuotationLineRequest, batches []string, invoiced bool) ReadyOrder {
	t.Helper()
	q := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", r.Tok, ordersports.CreateQuotationRequest{CustomerLeadID: r.F.LeadFor(t, r.Tok), Items: items})
	if q.Status != http.StatusCreated {
		t.Fatalf("create quotation: %d %s", q.Status, q.Body)
	}
	quoteID, _ := InvObj(t, q.Body)["quotation_id"].(string)
	ap := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quoteID+"/approve", r.Tok, nil)
	if ap.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.Status, ap.Body)
	}
	o := ReadyOrder{batches: batches}
	o.OrderID, _ = InvObj(t, ap.Body)["order_id"].(string)
	o.OrderPath = "/api/v1/orders/orders/" + o.OrderID
	PayToken(t, r.F, r.Tok, o.OrderID, 25000)
	if x := r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/confirm", r.Tok, nil); x.Status != http.StatusOK {
		t.Fatalf("confirm: %d %s", x.Status, x.Body)
	}
	WaitFor(t, "the confirmed order reserves its stock", func() bool {
		n, _ := r.MovementsOf(t, o.OrderID, "reservation")
		return n == int64(len(batches))
	})
	EnsureStockHeld(t, r.F, r.Tok, o.OrderPath)
	if x := r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/pack", r.Tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500}); x.Status != http.StatusOK {
		t.Fatalf("pack: %d %s", x.Status, x.Body)
	}
	if invoiced {
		if x := r.F.AuthedJSON(t, http.MethodPost, o.OrderPath+"/invoice", r.Tok, nil); x.Status != http.StatusOK {
			t.Fatalf("invoice: %d %s", x.Status, x.Body)
		}
		// the invoice is owed a moment later; an order cancel waits for that (409 receivable_opening before)
		WaitForReceivableOpen(t, r.F, r.Tok, o.OrderPath)
	}
	mk := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", r.Tok, dispatchports.CreateConsignmentNoteRequest{OrderID: o.OrderID, CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500})
	if mk.Status != http.StatusCreated {
		t.Fatalf("note: %d %s", mk.Status, mk.Body)
	}
	o.NoteID, _ = InvObj(t, mk.Body)["consignment_note_id"].(string)
	return o
}

// oneLine is the common order: 10 units of one fresh product, on one fresh batch of qty units.
func (r TxRig) OneLine(t *testing.T, sku string, qty int) (ReadyOrder, string, string) {
	t.Helper()
	productID := InvCreateProduct(t, r.F, r.Tok, sku, nil)
	batchID := r.Batch(t, productID, "LOT-"+sku, qty)
	return r.ReadyOrder(t, []ordersports.QuotationLineRequest{Line(productID, sku)}, []string{batchID}), productID, batchID
}

func (r TxRig) Dispatch(t *testing.T, noteID, docket string) HttpResp {
	t.Helper()
	return r.F.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+noteID+"/dispatch", r.Tok, dispatchports.MarkDispatchedRequest{DocketNumber: docket})
}

// world is everything a dispatch may change in the database, as one comparable string: the
// batches' stock, the order's movements, the order and the note. What it published is seen on the
// bus (busRecorder).
func (r TxRig) World(t *testing.T, o ReadyOrder) string {
	t.Helper()
	var b strings.Builder
	r.InCompany(t, func(tx pgx.Tx) error {
		for _, id := range slices.Sorted(slices.Values(o.batches)) {
			onHand, reserved, version, err := inventorytest.BatchStock(t.Context(), tx, id)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "batch[%d/%d v%d] ", onHand, reserved, version)
		}
		totals, err := inventorytest.MovementTotals(t.Context(), tx, tenancy.ID(r.Tid), o.OrderID)
		if err != nil {
			return err
		}
		for _, m := range totals {
			fmt.Fprintf(&b, "%s[%dx %d] ", m.Type, m.Rows, m.Sum)
		}
		state, dispatched, err := orderstest.OrderState(t.Context(), tx, o.OrderID)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "order[%s dispatched=%v] ", state, dispatched)
		n, err := dispatchtest.NoteByID(t.Context(), tx, o.NoteID)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "note[%s %q] ", n.Status, n.DocketNumber)
		return nil
	})
	return b.String()
}

// stockOf is a batch's on-hand and reserved units.
func (r TxRig) StockOf(t *testing.T, batchID string) (onHand, reserved int64) {
	t.Helper()
	r.InCompany(t, func(tx pgx.Tx) (err error) {
		onHand, reserved, _, err = inventorytest.BatchStock(t.Context(), tx, batchID)
		return err
	})
	return onHand, reserved
}

// movementsOf is the sum of an order's movement rows of one type.
func (r TxRig) MovementsOf(t *testing.T, orderID, typ string) (rows, sum int64) {
	t.Helper()
	r.InCompany(t, func(tx pgx.Tx) (err error) {
		rows, sum, _, err = inventorytest.MovementsOfTypes(t.Context(), tx, tenancy.ID(r.Tid), orderID, typ)
		return err
	})
	return rows, sum
}

// ageBatch moves a batch's printed expiry into the past.
func (r TxRig) AgeBatch(t *testing.T, batchID string) {
	t.Helper()
	now := time.Now().UTC()
	r.InCompany(t, func(tx pgx.Tx) error {
		return inventorytest.SetBatchExpiry(t.Context(), tx, batchID, expiry.MonthEnd(now.Year(), now.Month()-1))
	})
}

// note reads a consignment note over the API.
func (r TxRig) Note(t *testing.T, noteID string) dispatchports.ConsignmentNoteDto {
	t.Helper()
	x := r.F.AuthedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+noteID, r.Tok, nil)
	var n dispatchports.ConsignmentNoteDto
	if x.Status != http.StatusOK || json.Unmarshal(x.Body, &n) != nil {
		t.Fatalf("get note: %d %s", x.Status, x.Body)
	}
	return n
}

// waitNote waits for the saga to settle the note in the status and returns it.
func (r TxRig) WaitNote(t *testing.T, noteID, status string) dispatchports.ConsignmentNoteDto {
	t.Helper()
	var n dispatchports.ConsignmentNoteDto
	WaitFor(t, "the note is "+status, func() bool {
		n = dispatchports.ConsignmentNoteDto{} // a field the answer leaves out must not keep an earlier poll's value
		x := r.F.AuthedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+noteID, r.Tok, nil)
		return x.Status == http.StatusOK && json.Unmarshal(x.Body, &n) == nil && n.Status == status
	})
	return n
}

// scalar reads one value of the company's rows; the caller supplies the statement.
func (r TxRig) scalar(t *testing.T, query string, args ...any) string {
	t.Helper()
	var out string
	r.InCompany(t, func(tx pgx.Tx) error { return tx.QueryRow(t.Context(), query, args...).Scan(&out) })
	return out
}

func (r TxRig) OrderState(t *testing.T, orderID string) string {
	t.Helper()
	var state string
	r.InCompany(t, func(tx pgx.Tx) (err error) {
		state, _, err = orderstest.OrderState(t.Context(), tx, orderID)
		return err
	})
	return state
}

func (r TxRig) noteRow(t *testing.T, noteID string) dispatchdb.DispatchConsignmentNote {
	t.Helper()
	var n dispatchdb.DispatchConsignmentNote
	r.InCompany(t, func(tx pgx.Tx) (err error) {
		n, err = dispatchtest.NoteByID(t.Context(), tx, noteID)
		return err
	})
	return n
}

func (r TxRig) NoteStatus(t *testing.T, noteID string) string {
	t.Helper()
	return r.noteRow(t, noteID).Status
}

func (r TxRig) AttemptOf(t *testing.T, noteID string) string {
	t.Helper()
	if a := r.noteRow(t, noteID).DispatchAttemptID; a.Valid {
		return pgconv.UUIDFromPg(a).String()
	}
	return ""
}

// dispatched is a dispatch that must be taken: 200 with the note as its GET shows it.
func (r TxRig) Dispatched(t *testing.T, noteID, docket string) dispatchports.ConsignmentNoteDto {
	t.Helper()
	x := r.Dispatch(t, noteID, docket)
	var n dispatchports.ConsignmentNoteDto
	if x.Status != http.StatusOK || json.Unmarshal(x.Body, &n) != nil {
		t.Fatalf("dispatch: %d %s; want 200 with the note", x.Status, x.Body)
	}
	return n
}

// quiet is the window a negative proof gives the worker to do what must not happen: nothing is
// published, so there is no event to wait for.
func Quiet(t *testing.T) {
	t.Helper()
	time.Sleep(1500 * time.Millisecond) // arch-test:wait-justified — negative proof: nothing may happen, so there is no event to wait for
}

func (r TxRig) ReleaseHandler() inventorycommand.ReleaseOrderStockHandler {
	tx := pg.NewTransactor(r.F.Pool)
	movements := inventoryadapters.NewStockMovementRepository(r.F.Pool, tx)
	return inventorycommand.NewReleaseOrderStockHandler(tx, inventoryadapters.NewBatchRepository(r.F.Pool, tx), movements, movements,
		time.Now, func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) })
}

// release drains an order's hold the way a cancelled order does.
func (r TxRig) Release(t *testing.T, orderID string) {
	t.Helper()
	if _, err := r.ReleaseHandler().Handle(r.TenantCtx(t), inventorycommand.ReleaseOrderStockCommand{TenantID: tenancy.ID(r.Tid), OrderID: orderID, ActorMembershipID: r.Actor, Reason: "test"}); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// reviveBatch gives a batch a valid printed expiry again.
func (r TxRig) ReviveBatch(t *testing.T, batchID string) {
	t.Helper()
	r.InCompany(t, func(tx pgx.Tx) error {
		return inventorytest.SetBatchExpiry(t.Context(), tx, batchID, ValidBatchExpiry())
	})
}

// tamper adds one ledger row of the order's first reservation, with the given type and quantity.
func (r TxRig) Tamper(t *testing.T, orderID, typ string, qty int) {
	t.Helper()
	r.InCompany(t, func(tx pgx.Tx) error {
		return inventorytest.TamperMovement(t.Context(), tx, tenancy.ID(r.Tid), orderID, typ, int64(qty))
	})
}

// republish puts an event on the bus again under a new message id, the way a redelivery after a lost ack does.
func Republish[E messaging.OutboxEvent](t *testing.T, r TxRig, topic string, e E) {
	t.Helper()
	if err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Tid), func(ctx context.Context, tx pgx.Tx) error {
		return messaging.PublishOutbox(ctx, tx, topic, uuid.MustParse(r.Tid), []E{e})
	}); err != nil {
		t.Fatalf("publish %s again: %v", e.Topic(), err)
	}
}

// dispatchRefusedWith dispatches a note over the API, expects the saga to take it (200), and waits for the note
// to fail with the code: a refusal of the order or the goods is the saga's answer, no longer the POST's.
func DispatchRefusedWith(t *testing.T, f HTTPFixture, tok, noteID, docket, code string) {
	t.Helper()
	path := "/api/v1/dispatch/consignment-notes/" + noteID
	if x := f.AuthedJSON(t, http.MethodPost, path+"/dispatch", tok, dispatchports.MarkDispatchedRequest{DocketNumber: docket}); x.Status != http.StatusOK {
		t.Fatalf("dispatch: %d %s; want 200 (the saga answers the refusal)", x.Status, x.Body)
	}
	var n dispatchports.ConsignmentNoteDto
	WaitFor(t, "the note fails with "+code, func() bool {
		return json.Unmarshal(f.AuthedJSON(t, http.MethodGet, path, tok, nil).Body, &n) == nil && n.Status == "dispatch_failed"
	})
	if n.DispatchFailure == nil || n.DispatchFailure.Code != code {
		t.Fatalf("failure %+v; want %s", n.DispatchFailure, code)
	}
}
