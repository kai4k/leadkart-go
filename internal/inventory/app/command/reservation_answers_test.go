package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

type reserveRig struct {
	batches  *batchtest.FakeRepository
	requests *stockrequesttest.FakeRepository
	outbox   *fakeEnqueuer
	handler  command.ReserveOrderStockHandler
	actor    membership.ID
	product  *product.Product
}

func newReserveRig(t *testing.T) reserveRig {
	t.Helper()
	r := reserveRig{
		batches:  newFakeBatchRepo(),
		requests: stockrequesttest.NewFakeRepository(),
		outbox:   &fakeEnqueuer{},
		actor:    newMembershipID(t),
	}
	r.product = seedProduct(t, newFakeProductRepo(), newTenantID(t), r.actor, "SKU-ANS")
	r.handler = command.NewReserveOrderStockHandler(&fakeUoW{}, r.batches, newFakeMovementRepo(), &fakeReservationLedger{},
		r.requests, r.outbox, policytest.Default(), fixedClock, testNewMovementID)
	return r
}

func (r reserveRig) command(p *product.Product, qty int64) command.ReserveOrderStockCommand {
	return command.ReserveOrderStockCommand{RequestID: uuid.New(), TenantID: p.TenantID(), OrderID: uuid.NewString(),
		ActorMembershipID: r.actor, Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: qty}}}
}

func (r reserveRig) row(t *testing.T, cmd command.ReserveOrderStockCommand) *stockrequest.Request {
	t.Helper()
	row, err := r.requests.GetByID(t.Context(), cmd.TenantID, stockrequest.ID(cmd.RequestID.String()))
	require.NoError(t, err)
	return row
}

func TestReserveOrderStock_AnswersHeldWithAllocations(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	second := seedProduct(t, newFakeProductRepo(), r.product.TenantID(), r.actor, "SKU-ANS-2")
	b1 := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 30)
	b2 := seedBatchLaterExpiryWithStock(t, r.batches, r.product, r.actor, "B2", 50)
	b3 := seedBatchWithStock(t, r.batches, second, r.actor, "C1", 10)
	cmd := r.command(r.product, 40)
	cmd.Lines = append(cmd.Lines, command.ReserveLine{ProductID: second.ID(), Quantity: 5})

	res, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.True(t, res.Reserved)
	require.Len(t, r.outbox.events, 1)
	held, ok := r.outbox.events[0].(integrationevents.OrderStockReservedV1)
	require.True(t, ok)
	require.Equal(t, cmd.OrderID, held.OrderID.String())
	require.Equal(t, cmd.RequestID, held.ReservationRequestID)
	require.Equal(t, cmd.TenantID.String(), held.TenantIDClaim.String())
	got := map[string]int64{}
	for _, a := range held.Allocations {
		got[a.BatchID.String()] = a.Quantity
	}
	require.Equal(t, map[string]int64{b1.ID().String(): 30, b2.ID().String(): 10, b3.ID().String(): 5}, got)
	require.Equal(t, stockrequest.OutcomeDone, r.row(t, cmd).Outcome())
}

func TestOrderStockReserved_CarriesThePrintedBatchFacts(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	b := seedBatchExpiryMrpStock(t, r.batches, r.product, r.actor, "B-7", time.Date(2028, 3, 31, 0, 0, 0, 0, time.UTC), 12050, 10)

	_, err := r.handler.Handle(t.Context(), r.command(r.product, 4))

	require.NoError(t, err)
	held, ok := r.outbox.events[0].(integrationevents.OrderStockReservedV1)
	require.True(t, ok)
	require.Equal(t, []integrationevents.ReservedAllocation{{
		ProductID: uuid.MustParse(r.product.ID().String()), BatchID: uuid.MustParse(b.ID().String()), BatchNumber: "B-7",
		ExpiryMonth: "2028-03", ManufacturedOn: "2026-01-01", MRPPaise: 12050, Quantity: 4,
	}}, held.Allocations)
	require.Equal(t, fixedNow.UTC(), held.ReservedAtUTC)
}

func TestReserveOrderStock_ShortfallIsDecidedOnce(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	cmd := r.command(r.product, 40)
	first, err := r.handler.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, first.Shortfalls, 1)
	row := r.row(t, cmd)
	require.Equal(t, stockrequest.OutcomeRefused, row.Outcome())
	require.Equal(t, stockrequest.ReasonStockShort, row.Reason())
	// the stock arrives, then the confirm is redelivered
	b := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 100)

	again, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.False(t, again.Reserved)
	require.False(t, again.Voided)
	require.Equal(t, first.Shortfalls, again.Shortfalls)
	require.Zero(t, b.QuantityReserved(), "a decided request never reserves later")
	require.Len(t, r.outbox.events, 2)
	require.Equal(t, r.outbox.events[0], r.outbox.events[1], "the same answer again")
	failed, ok := r.outbox.events[0].(integrationevents.StockReservationFailedV1)
	require.True(t, ok)
	require.Equal(t, cmd.RequestID, failed.ReservationRequestID)
}

func TestReserveOrderStock_ShortfallNamesTheGap(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	mrp := int64(12050)
	b, err := batch.NewImported(testNewBatchID(), r.product.ID(), r.product.TenantID(), r.actor, uuid.Nil,
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "NOEXP"},
		batch.ImportSpec{BatchNumber: "B-NOEXP", MRPPaise: &mrp}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 50, fixedNow, fixedNow))
	require.NoError(t, r.batches.Add(t.Context(), b))

	_, err = r.handler.Handle(t.Context(), r.command(r.product, 5))

	require.NoError(t, err)
	failed, ok := r.outbox.events[0].(integrationevents.StockReservationFailedV1)
	require.True(t, ok)
	require.Equal(t, &integrationevents.ReservationGap{
		BatchID: uuid.MustParse(b.ID().String()), BatchNumber: "B-NOEXP", Field: batch.FieldExpiryDate,
	}, failed.Gap)
}

func TestReserveOrderStock_RedeliveredHeldIsAnsweredAgain(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	b := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 100)
	cmd := r.command(r.product, 10)
	_, err := r.handler.Handle(t.Context(), cmd)
	require.NoError(t, err)

	again, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.True(t, again.AlreadyReserved)
	require.EqualValues(t, 10, b.QuantityReserved())
	require.Len(t, r.outbox.events, 2)
	require.Equal(t, r.outbox.events[0], r.outbox.events[1])
}

func TestReserveOrderStock_VoidedRequestAnswersNothing(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	cmd := r.command(r.product, 10)
	voided, err := stockrequest.NewRefused(stockrequest.ID(cmd.RequestID.String()), cmd.TenantID, stockrequest.KindOrderReservation,
		cmd.OrderID, stockrequest.ReasonOrderReopened, []byte(`{}`), r.actor, fixedNow)
	require.NoError(t, err)
	require.NoError(t, r.requests.Add(t.Context(), voided))

	res, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.True(t, res.Voided)
	require.Empty(t, r.outbox.events)
}
