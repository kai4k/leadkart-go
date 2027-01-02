package command_test

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement/stockmovementtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

// inlineTenantUoW runs the closure inline: the in-memory fakes have no transaction to open.
type inlineTenantUoW struct{ runs int }

func (u *inlineTenantUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(ctx context.Context) error) error {
	u.runs++
	return fn(ctx)
}

var _ pg.TenantUnitOfWork = (*inlineTenantUoW)(nil)

// requestRig is the fakes a stock request handler runs on.
type requestRig struct {
	uow       *inlineTenantUoW
	requests  *stockrequesttest.FakeRepository
	products  *producttest.FakeRepository
	batches   *batchtest.FakeRepository
	movements *stockmovementtest.FakeRepository
	ledger    *fakeReservationLedger
	outbox    *fakeEnqueuer
	tid       tenancy.ID
	actor     memberid.ID
}

func newRequestRig(t *testing.T) *requestRig {
	t.Helper()
	return &requestRig{uow: &inlineTenantUoW{}, requests: stockrequesttest.NewFakeRepository(), products: newFakeProductRepo(),
		batches: newFakeBatchRepo(), movements: newFakeMovementRepo(), ledger: &fakeReservationLedger{}, outbox: &fakeEnqueuer{},
		tid: newTenantID(t), actor: newMembershipID(t)}
}

func (r *requestRig) ship() command.ShipOrderForDispatchHandler {
	return command.NewShipOrderForDispatchHandler(r.uow, r.requests, r.batches, r.movements, r.ledger, policytest.Default(), r.outbox, fixedClock, testNewMovementID)
}

func (r *requestRig) receive() command.ReceiveGoodsReceiptHandler {
	return command.NewReceiveGoodsReceiptHandler(r.uow, r.requests, r.products, r.batches, r.movements, policytest.Default(), r.outbox, fixedClock, testNewBatchID, testNewMovementID)
}

func (r *requestRig) returns() command.ReturnDebitNoteGoodsHandler {
	return command.NewReturnDebitNoteGoodsHandler(r.uow, r.requests, r.batches, r.movements, policytest.Default(), r.outbox, fixedClock, testNewMovementID)
}

// only answers the one event the handler enqueued, as its concrete type.
func only[T integrationevents.Event](t *testing.T, r *requestRig) T {
	t.Helper()
	require.Len(t, r.outbox.events, 1)
	got, ok := r.outbox.events[0].(T)
	require.True(t, ok, "enqueued %T", r.outbox.events[0])
	return got
}

func (r *requestRig) decided(t *testing.T, id uuid.UUID) *stockrequest.Request {
	t.Helper()
	got, err := r.requests.GetByID(t.Context(), r.tid, stockrequest.ID(id.String()))
	require.NoError(t, err)
	return got
}

// ----- ShipOrderForDispatch --------------------------------------------------

// shipped seeds a product with one batch holding 40 units, 10 of them held for the order, and the command that ships it.
func (r *requestRig) shipped(t *testing.T) (*batch.Batch, command.ShipOrderForDispatchCommand) {
	t.Helper()
	p := seedProduct(t, r.products, r.tid, r.actor, "SKU-SAGA-1")
	b := seedBatchWithStock(t, r.batches, p, r.actor, "B1", 40)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow))
	r.ledger.outstanding = []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 10}}
	return b, command.ShipOrderForDispatchCommand{
		TenantID: r.tid, RequestID: uuid.New(), OrderID: uuid.New(), ConsignmentNoteID: uuid.New(), Actor: r.actor,
		Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: 10}},
	}
}

func TestShipOrderForDispatch_ShipsAndAnswersShipped(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	b, cmd := r.shipped(t)

	require.NoError(t, r.ship().Handle(t.Context(), cmd))

	require.EqualValues(t, 30, b.QuantityOnHand())
	require.Zero(t, b.QuantityReserved(), "the hold is zero")
	require.Equal(t, 1, countMovements(r.movements, batch.MovementRelease))
	require.Equal(t, 1, countMovements(r.movements, batch.MovementOutbound))
	require.Len(t, r.movements.Movements, 2, "two movement rows per batch")
	shipped := only[integrationevents.OrderStockShippedV1](t, r)
	require.Equal(t, cmd.OrderID, shipped.OrderID)
	require.Equal(t, cmd.RequestID, shipped.AttemptID)
	require.Equal(t, 1, shipped.BatchCount)
	require.Equal(t, uuid.MustParse(cmd.Actor.String()), shipped.ShippedByMembership)
	require.Equal(t, uuid.MustParse(r.tid.String()), shipped.TenantID())
	row := r.decided(t, cmd.RequestID)
	require.Equal(t, stockrequest.OutcomeDone, row.Outcome())
	require.Equal(t, stockrequest.KindOrderShipment, row.Kind())
	require.Equal(t, cmd.OrderID.String(), row.SourceID())
}

func TestShipOrderForDispatch_RefusalsMoveNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit func(r *requestRig, b *batch.Batch, cmd *command.ShipOrderForDispatchCommand)
		want stockrequest.Reason
		at   time.Time // the clock; fixedNow when zero
	}{
		"not held": {want: stockrequest.ReasonOrderStockNotHeld, edit: func(r *requestRig, _ *batch.Batch, _ *command.ShipOrderForDispatchCommand) {
			r.ledger.outstanding = nil
		}},
		"less held than confirmed": {want: stockrequest.ReasonOrderStockMismatch, edit: func(_ *requestRig, _ *batch.Batch, cmd *command.ShipOrderForDispatchCommand) {
			cmd.Expected[0].Quantity = 12
		}},
		"more held than confirmed": {want: stockrequest.ReasonOrderStockMismatch, edit: func(_ *requestRig, _ *batch.Batch, cmd *command.ShipOrderForDispatchCommand) {
			cmd.Expected[0].Quantity = 8
		}},
		"a product not on the order": {want: stockrequest.ReasonOrderStockMismatch, edit: func(_ *requestRig, _ *batch.Batch, cmd *command.ShipOrderForDispatchCommand) {
			cmd.Expected[0].ProductID = uuid.NewString()
		}},
		"no expected items": {want: stockrequest.ReasonOrderStockMismatch, edit: func(_ *requestRig, _ *batch.Batch, cmd *command.ShipOrderForDispatchCommand) {
			cmd.Expected = nil
		}},
		"a held batch past its printed expiry": {want: stockrequest.ReasonOrderStockExpired, at: time.Date(2029, 6, 1, 0, 0, 0, 0, time.UTC),
			edit: func(*requestRig, *batch.Batch, *command.ShipOrderForDispatchCommand) {}},
		"a held batch blocked": {want: stockrequest.ReasonOrderStockExpired,
			edit: func(r *requestRig, b *batch.Batch, _ *command.ShipOrderForDispatchCommand) {
				require.NoError(t, b.Block(r.actor, "recall", fixedNow))
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequestRig(t)
			b, cmd := r.shipped(t)
			c.edit(r, b, &cmd)
			h := r.ship()
			if !c.at.IsZero() {
				h = command.NewShipOrderForDispatchHandler(r.uow, r.requests, r.batches, r.movements, r.ledger, policytest.Default(), r.outbox,
					func() time.Time { return c.at }, testNewMovementID)
			}

			require.NoError(t, h.Handle(t.Context(), cmd), "a refusal is an answer, never an error")

			refused := only[integrationevents.OrderStockShipRefusedV1](t, r)
			require.Equal(t, string(c.want), refused.Reason)
			require.Equal(t, cmd.RequestID, refused.AttemptID)
			require.Equal(t, cmd.OrderID, refused.OrderID)
			require.EqualValues(t, 40, b.QuantityOnHand(), "no batch was updated")
			require.Zero(t, r.movements.AddCalls)
			row := r.decided(t, cmd.RequestID)
			require.Equal(t, stockrequest.OutcomeRefused, row.Outcome())
			require.Equal(t, c.want, row.Reason())
		})
	}
}

func TestShipOrderForDispatch_ARequestAlreadyDecidedIsAnsweredAgain(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	b, cmd := r.shipped(t)
	h := r.ship()
	require.NoError(t, h.Handle(t.Context(), cmd))
	moved := r.movements.AddCalls

	r.ledger.outstanding = nil // the hold changed since
	cmd.Expected[0].Quantity = 99
	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Len(t, r.outbox.events, 2)
	first, err := json.Marshal(r.outbox.events[0])
	require.NoError(t, err)
	second, err := json.Marshal(r.outbox.events[1])
	require.NoError(t, err)
	require.JSONEq(t, string(first), string(second), "the first answer, byte for byte")
	require.Equal(t, moved, r.movements.AddCalls, "no movement written")
	require.EqualValues(t, 30, b.QuantityOnHand())
	require.Len(t, r.requests.Requests, 1)
}

// ----- ReceiveGoodsReceipt ---------------------------------------------------

func receiptLine(no int, p *product.Product, number string) command.ReceiptStockLine {
	return command.ReceiptStockLine{
		LineNo: no, ProductID: p.ID(), BatchNumber: number,
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC),
		ManufacturerName: "Sun Remedies", ManufacturingLicenceNumber: "ML-77", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10,
	}
}

func receiptCmd(r *requestRig, lines ...command.ReceiptStockLine) command.ReceiveGoodsReceiptCommand {
	return command.ReceiveGoodsReceiptCommand{TenantID: r.tid, RequestID: uuid.New(), Reference: "GRN-0001", Actor: r.actor, Lines: lines}
}

func TestReceiveGoodsReceipt_TakesEveryLineIn(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RC-OK")
	existing := seedBatch(t, r.batches, p, r.actor, "LOT-OLD") // expiry 2028-01-31, MRP 25000
	onOld := receiptLine(2, p, "LOT-OLD")
	onOld.MRPPaise = 25000
	// the same new batch twice in one receipt: the second line adds to what the first made
	cmd := receiptCmd(r, receiptLine(1, p, "LOT-NEW"), onOld, receiptLine(3, p, "LOT-NEW"))

	require.NoError(t, r.receive().Handle(t.Context(), cmd))

	got := only[integrationevents.PurchasedStockReceivedV1](t, r)
	require.Equal(t, cmd.RequestID, got.ReceiptID)
	require.Len(t, got.Lines, 3)
	require.Equal(t, 1, got.Lines[0].LineNo)
	require.True(t, got.Lines[0].Created)
	require.Equal(t, uuid.MustParse(existing.ID().String()), got.Lines[1].BatchID)
	require.False(t, got.Lines[1].Created)
	require.Equal(t, got.Lines[0].BatchID, got.Lines[2].BatchID)
	require.False(t, got.Lines[2].Created)
	require.Len(t, r.batches.Batches, 2)
	require.EqualValues(t, 20, r.batches.Batches[batch.ID(got.Lines[0].BatchID.String())].QuantityOnHand())
	require.Equal(t, stockrequest.OutcomeDone, r.decided(t, cmd.RequestID).Outcome())
	require.Equal(t, stockrequest.KindPurchaseReceipt, r.decided(t, cmd.RequestID).Kind())
}

func TestReceiveGoodsReceipt_AllLinesOrNone(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RC-ALL")
	seedBatch(t, r.batches, p, r.actor, "LOT-OLD")
	bad := receiptLine(2, p, "LOT-OLD") // another MRP than the batch carries
	bad.MRPPaise = 99999
	cmd := receiptCmd(r, receiptLine(1, p, "LOT-NEW"), bad)

	require.NoError(t, r.receive().Handle(t.Context(), cmd))

	refused := only[integrationevents.PurchasedStockRefusedV1](t, r)
	require.Equal(t, string(stockrequest.ReasonBatchMismatch), refused.Reason)
	require.Equal(t, 2, refused.LineNo)
	require.Equal(t, cmd.RequestID, refused.ReceiptID)
	require.Len(t, r.batches.Batches, 1, "line 1's batch was not made")
	require.Zero(t, r.movements.AddCalls)
	require.Equal(t, stockrequest.OutcomeRefused, r.decided(t, cmd.RequestID).Outcome())
}

func TestReceiveGoodsReceipt_RefusalsNameTheirCode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit func(r *requestRig, p *product.Product, l *command.ReceiptStockLine)
		want stockrequest.Reason
	}{
		"a product that is not the company's": {want: stockrequest.ReasonProductNotFound, edit: func(_ *requestRig, _ *product.Product, l *command.ReceiptStockLine) {
			l.ProductID = product.ID(uuid.NewString())
		}},
		"an inactive product": {want: stockrequest.ReasonProductInactive, edit: func(r *requestRig, p *product.Product, _ *command.ReceiptStockLine) {
			require.NoError(t, r.products.UpdateByID(t.Context(), r.tid, p.ID(), func(x *product.Product) (bool, error) {
				return true, x.Deactivate(r.actor, fixedNow)
			}))
		}},
		"a batch past its printed expiry": {want: stockrequest.ReasonBatchExpired, edit: func(_ *requestRig, _ *product.Product, l *command.ReceiptStockLine) {
			l.ManufactureDate, l.ExpiryDate = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 1, 31, 0, 0, 0, 0, time.UTC)
		}},
		"a manufacture date in the future": {want: stockrequest.ReasonInvalidBatch, edit: func(_ *requestRig, _ *product.Product, l *command.ReceiptStockLine) {
			l.ManufactureDate = fixedNow.AddDate(0, 1, 0)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequestRig(t)
			p := seedProduct(t, r.products, r.tid, r.actor, "RC-R")
			l := receiptLine(1, p, "LOT-X")
			c.edit(r, p, &l)
			cmd := receiptCmd(r, l)

			require.NoError(t, r.receive().Handle(t.Context(), cmd))

			refused := only[integrationevents.PurchasedStockRefusedV1](t, r)
			require.Equal(t, string(c.want), refused.Reason)
			require.Equal(t, 1, refused.LineNo)
			require.Empty(t, r.batches.Batches)
			require.Zero(t, r.movements.AddCalls, "no movement was written")
			row := r.decided(t, cmd.RequestID)
			require.Equal(t, stockrequest.OutcomeRefused, row.Outcome())
			require.Equal(t, c.want, row.Reason())
		})
	}
}

func TestReceiveGoodsReceipt_MakerRefusalCarriesFieldAndCode(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RC-MK")
	l := receiptLine(1, p, "LOT-M")
	l.ManufacturingLicenceNumber = ""
	cmd := receiptCmd(r, l)

	require.NoError(t, r.receive().Handle(t.Context(), cmd))

	refused := only[integrationevents.PurchasedStockRefusedV1](t, r)
	require.Equal(t, string(stockrequest.ReasonInvalidBatch), refused.Reason)
	require.Equal(t, "manufacturing_licence_number", refused.Field)
	require.Equal(t, "required", refused.FieldCode)
	require.Equal(t, 1, refused.LineNo)
}

func TestReceiveGoodsReceipt_ABatchCreatedConcurrentlyIsRetriedNotRefused(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RC-RACE")
	r.batches.AddErr = batch.ErrBatchNumberTaken // another path made the batch between the read and the insert
	cmd := receiptCmd(r, receiptLine(1, p, "LOT-RACE"))

	err := r.receive().Handle(t.Context(), cmd)

	require.ErrorIs(t, err, batch.ErrBatchNumberTaken)
	require.Empty(t, r.outbox.events, "nothing is answered: the delivery is retried")
	require.Empty(t, r.requests.Requests)
}

func TestReceiveGoodsReceipt_ARequestAlreadyDecidedIsAnsweredAgain(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p := seedProduct(t, r.products, r.tid, r.actor, "RC-AGAIN")
	cmd := receiptCmd(r, receiptLine(1, p, "LOT-A"))
	h := r.receive()
	require.NoError(t, h.Handle(t.Context(), cmd))
	moved := r.movements.AddCalls

	cmd.Lines[0].Quantity = 999
	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Len(t, r.outbox.events, 2)
	first, err := json.Marshal(r.outbox.events[0])
	require.NoError(t, err)
	second, err := json.Marshal(r.outbox.events[1])
	require.NoError(t, err)
	require.JSONEq(t, string(first), string(second))
	require.Equal(t, moved, r.movements.AddCalls)
}

// ----- ReturnDebitNoteGoods --------------------------------------------------

// quarantined seeds a batch of a new product holding 100 units, quarantine of them set apart.
func (r *requestRig) quarantined(t *testing.T, sku string, quarantine int64) *batch.Batch {
	t.Helper()
	p := seedProduct(t, r.products, r.tid, r.actor, sku)
	b := seedBatchWithStock(t, r.batches, p, r.actor, "LOT-"+sku, 100)
	if quarantine > 0 {
		require.NoError(t, b.ApplyMovement(batch.MovementQuarantine, quarantine, fixedNow, fixedNow))
	}
	return b
}

func returnCmd(r *requestRig, returns ...command.BatchQuantity) command.ReturnDebitNoteGoodsCommand {
	return command.ReturnDebitNoteGoodsCommand{TenantID: r.tid, RequestID: uuid.New(), Reference: "DN-0001", Actor: r.actor, Returns: returns}
}

func TestReturnDebitNoteGoods_SendsTheBatchesBack(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	a, b := r.quarantined(t, "RT-A", 40), r.quarantined(t, "RT-B", 20)
	cmd := returnCmd(r, command.BatchQuantity{BatchID: b.ID(), Quantity: 20}, command.BatchQuantity{BatchID: a.ID(), Quantity: 30})

	require.NoError(t, r.returns().Handle(t.Context(), cmd))

	got := only[integrationevents.StockReturnedToMakerV1](t, r)
	require.Equal(t, cmd.RequestID, got.NoteID)
	require.EqualValues(t, 70, a.QuantityOnHand())
	require.EqualValues(t, 80, b.QuantityOnHand())
	require.Equal(t, fixedNow.UTC(), a.CommittedAt(), "a return to the maker commits the batch")
	require.Equal(t, fixedNow.UTC(), b.CommittedAt())
	require.Equal(t, 2, countMovements(r.movements, batch.MovementReturnToMaker))
	row := r.decided(t, cmd.RequestID)
	require.Equal(t, stockrequest.OutcomeDone, row.Outcome())
	require.Equal(t, stockrequest.KindMakerReturn, row.Kind())
}

func TestReturnDebitNoteGoods_AllBatchesOrNone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		want stockrequest.Reason
		// returns builds the batches of the note: the first is fine, the second is the one refused
		returns func(a, b *batch.Batch) ([]command.BatchQuantity, string)
	}{
		"a batch with too little in quarantine": {want: stockrequest.ReasonNotQuarantined, returns: func(a, b *batch.Batch) ([]command.BatchQuantity, string) {
			return []command.BatchQuantity{{BatchID: a.ID(), Quantity: 10}, {BatchID: b.ID(), Quantity: 10}}, b.ID().String()
		}},
		"a batch that is not the company's": {want: stockrequest.ReasonBatchNotFound, returns: func(a, _ *batch.Batch) ([]command.BatchQuantity, string) {
			gone := batch.ID(uuid.NewString())
			return []command.BatchQuantity{{BatchID: a.ID(), Quantity: 10}, {BatchID: gone, Quantity: 1}}, gone.String()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRequestRig(t)
			a, b := r.quarantined(t, "RT-C", 40), r.quarantined(t, "RT-D", 0)
			returns, refusedBatch := c.returns(a, b)
			cmd := returnCmd(r, returns...)
			require.NoError(t, r.returns().Handle(t.Context(), cmd))

			last := only[integrationevents.StockReturnRefusedV1](t, r)
			require.Equal(t, string(c.want), last.Reason)
			require.Equal(t, refusedBatch, last.BatchID.String())
			require.EqualValues(t, 40, a.QuantityQuarantined(), "the first batch is untouched")
			require.Zero(t, r.movements.AddCalls)
			require.Equal(t, stockrequest.OutcomeRefused, r.decided(t, cmd.RequestID).Outcome())
		})
	}
}

func TestReturnDebitNoteGoods_ARequestAlreadyDecidedIsAnsweredAgain(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	a := r.quarantined(t, "RT-E", 40)
	cmd := returnCmd(r, command.BatchQuantity{BatchID: a.ID(), Quantity: 10})
	h := r.returns()
	require.NoError(t, h.Handle(t.Context(), cmd))
	moved := r.movements.AddCalls

	cmd.Returns[0].Quantity = 35 // would be refused now: 30 left in quarantine
	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Len(t, r.outbox.events, 2)
	first, err := json.Marshal(r.outbox.events[0])
	require.NoError(t, err)
	second, err := json.Marshal(r.outbox.events[1])
	require.NoError(t, err)
	require.JSONEq(t, string(first), string(second))
	require.Equal(t, moved, r.movements.AddCalls)
	require.EqualValues(t, 30, a.QuantityQuarantined())
}

func TestStockRequests_AMalformedRequestDecidesNothing(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	_, cmd := r.shipped(t)
	nilID := cmd
	nilID.RequestID = uuid.Nil
	noActor := cmd
	noActor.Actor = ""

	require.ErrorIs(t, r.ship().Handle(t.Context(), nilID), batch.ErrInvalid, "every nil id would share one ledger row")
	require.ErrorIs(t, r.ship().Handle(t.Context(), noActor), batch.ErrInvalid)
	require.Empty(t, r.requests.Requests)
	require.Empty(t, r.outbox.events)
	require.Zero(t, r.movements.AddCalls)
}

// §1's motivating case: a refused request redelivered once it would pass is still refused. The ledger decided.
func TestShipOrderForDispatch_ARefusedRequestStaysRefused(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	b, cmd := r.shipped(t)
	held := r.ledger.outstanding
	r.ledger.outstanding = nil // not held: refused
	h := r.ship()
	require.NoError(t, h.Handle(t.Context(), cmd))

	r.ledger.outstanding = held // the hold is there now: a fresh request would ship
	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Len(t, r.outbox.events, 2)
	for _, ev := range r.outbox.events {
		refused, ok := ev.(integrationevents.OrderStockShipRefusedV1)
		require.True(t, ok, "enqueued %T", ev)
		require.Equal(t, string(stockrequest.ReasonOrderStockNotHeld), refused.Reason)
	}
	require.EqualValues(t, 40, b.QuantityOnHand())
	require.Zero(t, r.movements.AddCalls)
}

func TestReturnDebitNoteGoods_ARefusedRequestStaysRefused(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	a := r.quarantined(t, "RT-F", 0)
	cmd := returnCmd(r, command.BatchQuantity{BatchID: a.ID(), Quantity: 10})
	h := r.returns()
	require.NoError(t, h.Handle(t.Context(), cmd))

	require.NoError(t, r.batches.UpdateByID(t.Context(), r.tid, a.ID(), func(x *batch.Batch) (bool, error) {
		return true, x.ApplyMovement(batch.MovementQuarantine, 40, fixedNow, fixedNow)
	}))
	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Len(t, r.outbox.events, 2)
	for _, ev := range r.outbox.events {
		refused, ok := ev.(integrationevents.StockReturnRefusedV1)
		require.True(t, ok, "enqueued %T", ev)
		require.Equal(t, string(stockrequest.ReasonNotQuarantined), refused.Reason)
	}
	require.EqualValues(t, 40, a.QuantityQuarantined())
	require.Zero(t, r.movements.AddCalls)
}

// duelRequests is the ledger two deliveries of one request race on: the first read does not see the row
// the other delivery is committing, and the insert then conflicts.
type duelRequests struct {
	stockrequest.Repository
	hideOnce bool
}

func (d *duelRequests) GetByID(ctx context.Context, tid tenancy.ID, id stockrequest.ID) (*stockrequest.Request, error) {
	if d.hideOnce {
		d.hideOnce = false
		return nil, stockrequest.ErrNotFound
	}
	return d.Repository.GetByID(ctx, tid, id)
}

func TestShipOrderForDispatch_ADuelConflictsThenTheRetryAnswersAgain(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	b, cmd := r.shipped(t)
	h := r.ship()
	require.NoError(t, h.Handle(t.Context(), cmd)) // the delivery that won
	loser := command.NewShipOrderForDispatchHandler(r.uow, &duelRequests{Repository: r.requests, hideOnce: true}, r.batches, r.movements, r.ledger,
		policytest.Default(), r.outbox, fixedClock, testNewMovementID)
	r.ledger.outstanding = []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: product.ID(cmd.Expected[0].ProductID), Quantity: 10}}
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow)) // the loser would ship again

	err := loser.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, stockrequest.ErrAlreadyDecided, "the insert conflicts: returned, so the delivery retries")
	require.Len(t, r.outbox.events, 1, "the loser answered nothing")

	require.NoError(t, loser.Handle(t.Context(), cmd), "the retry finds the row")
	require.Len(t, r.outbox.events, 2)
	first, err := json.Marshal(r.outbox.events[0])
	require.NoError(t, err)
	again, err := json.Marshal(r.outbox.events[1])
	require.NoError(t, err)
	require.JSONEq(t, string(first), string(again))
}

// racingBatches is a batch repository another path writes to between the receipt's judge and its write:
// the first lookup of a batch number does not see the batch (the judge read before it was committed), the
// later ones do. underLock, when set, is the batch the row lock reads (another path changed it since the
// judge looked).
type racingBatches struct {
	batch.Repository
	hidden    int
	underLock *batch.Batch
}

func (r *racingBatches) GetByProductAndNumber(ctx context.Context, tid tenancy.ID, p product.ID, number string) (*batch.Batch, error) {
	if r.hidden > 0 {
		r.hidden--
		return nil, batch.ErrNotFound
	}
	return r.Repository.GetByProductAndNumber(ctx, tid, p, number)
}

func (r *racingBatches) UpdateByID(ctx context.Context, tid tenancy.ID, id batch.ID, fn func(*batch.Batch) (bool, error)) error {
	if r.underLock == nil {
		return r.Repository.UpdateByID(ctx, tid, id, fn)
	}
	_, err := fn(r.underLock)
	return err
}

// theConflictingBatch is the batch the other path committed: the printed expiry the line states, another MRP.
func theConflictingBatch(t *testing.T, rig *requestRig) (*product.Product, *batch.Batch) {
	t.Helper()
	p := seedProduct(t, rig.products, rig.tid, rig.actor, "RC-RACE-1")
	return p, seedBatch(t, rig.batches, p, rig.actor, "LOT-C") // expiry 2028-01-31, MRP 25000
}

func TestReceiveGoodsReceipt_ABatchCommittedAfterTheJudgeIsNeverMergedInto(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p, conflicting := theConflictingBatch(t, r)
	racing := &racingBatches{Repository: r.batches, hidden: 1}
	h := command.NewReceiveGoodsReceiptHandler(r.uow, r.requests, r.products, racing, r.movements, policytest.Default(), r.outbox, fixedClock, testNewBatchID, testNewMovementID)
	line := receiptLine(1, p, "LOT-C") // MRP 12000: not the batch that was committed
	cmd := receiptCmd(r, line)

	err := h.Handle(t.Context(), cmd)

	require.ErrorIs(t, err, batch.ErrBatchNumberTaken, "the judge saw no batch, the write found one: retry")
	require.Empty(t, r.outbox.events)
	require.Empty(t, r.requests.Requests)
	require.Zero(t, conflicting.QuantityOnHand(), "nothing was merged into the other path's batch")
	require.Zero(t, r.movements.AddCalls)

	require.NoError(t, h.Handle(t.Context(), cmd), "the retry judges against the batch that is there")
	refused := only[integrationevents.PurchasedStockRefusedV1](t, r)
	require.Equal(t, string(stockrequest.ReasonBatchMismatch), refused.Reason)
	require.Equal(t, 1, refused.LineNo)
	require.Zero(t, conflicting.QuantityOnHand())
	require.Equal(t, stockrequest.OutcomeRefused, r.decided(t, cmd.RequestID).Outcome())
}

func TestReceiveGoodsReceipt_ABatchChangedUnderTheRowLockIsJudgedAgain(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p, seeded := theConflictingBatch(t, r)
	// what the lock reads: the batch another path made with another MRP
	other, err := batch.New(seeded.ID(), p.ID(), r.tid, r.actor, batch.Spec{BatchNumber: "LOT-C", ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		ExpiryDate: seeded.ExpiryDate(), ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 99999, PurchasePricePaise: 1}, fixedNow)
	require.NoError(t, err)
	racing := &racingBatches{Repository: r.batches, underLock: other}
	h := command.NewReceiveGoodsReceiptHandler(r.uow, r.requests, r.products, racing, r.movements, policytest.Default(), r.outbox, fixedClock, testNewBatchID, testNewMovementID)
	line := receiptLine(1, p, "LOT-C")
	line.MRPPaise = 25000 // what the judge read: it matches

	err = h.Handle(t.Context(), receiptCmd(r, line))

	require.ErrorIs(t, err, command.ErrBatchMismatch, "judged again under the lock: returned, so the retry judges and refuses")
	require.Empty(t, r.outbox.events)
	require.Zero(t, r.movements.AddCalls)
	require.Zero(t, seeded.QuantityOnHand())
}

func TestReceivePurchasedStock_ABatchCommittedAfterTheJudgeIsNeverMergedInto(t *testing.T) {
	t.Parallel()
	r := newRequestRig(t)
	p, conflicting := theConflictingBatch(t, r)
	racing := &racingBatches{Repository: r.batches, hidden: 1}
	h := command.NewReceivePurchasedStockHandler(r.products, racing, r.movements, policytest.Default(), fixedClock, testNewBatchID, testNewMovementID)
	cmd := command.ReceivePurchasedStockCommand{
		TenantID: r.tid, ProductID: p.ID(), ActorMembershipID: r.actor, BatchNumber: "LOT-C",
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: conflicting.ExpiryDate(),
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10, SourceReference: "GRN-0001",
	}

	_, err := h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, batch.ErrBatchNumberTaken)
	require.Zero(t, conflicting.QuantityOnHand())

	_, err = h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, command.ErrBatchMismatch, "the bridge path keeps its mismatch refusal")
	require.Zero(t, conflicting.QuantityOnHand())
	require.Zero(t, r.movements.AddCalls)
}

func (r *requestRig) abandon() command.AbandonStockRequestHandler {
	return command.NewAbandonStockRequestHandler(r.uow, r.requests, r.outbox, fixedClock)
}
