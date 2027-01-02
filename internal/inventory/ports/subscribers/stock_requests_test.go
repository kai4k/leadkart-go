package subscribers_test

import (
	"context"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

type recorder[C any] struct {
	got []C
	err error
}

func (r *recorder[C]) Handle(_ context.Context, cmd C) error {
	r.got = append(r.got, cmd)
	return r.err
}

func TestOrderDispatchStarted_MapsTheEventToTheShipCommand(t *testing.T) {
	t.Parallel()
	rec := &recorder[command.ShipOrderForDispatchCommand]{}
	sub := subscribers.NewOrderDispatchStartedSubscriber(rec)
	evt := &ordersevents.OrderDispatchStartedV1{
		OrderID: uuid.New(), ConsignmentNoteID: uuid.New(), AttemptID: uuid.New(), RequestedByMembership: uuid.New(),
		Items:         []ordersevents.DispatchItem{{ProductID: uuid.New(), Quantity: 7}, {ProductID: uuid.New(), Quantity: 3}},
		TenantIDClaim: uuid.New(), OccurredAtUTC: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC),
	}

	require.NoError(t, sub.Handle(t.Context(), evt))

	require.Len(t, rec.got, 1)
	got := rec.got[0]
	require.Equal(t, evt.TenantIDClaim.String(), got.TenantID.String())
	require.Equal(t, evt.AttemptID, got.RequestID, "the request is the attempt")
	require.Equal(t, evt.OrderID, got.OrderID)
	require.Equal(t, evt.ConsignmentNoteID, got.ConsignmentNoteID)
	require.Equal(t, evt.RequestedByMembership.String(), got.Actor.String())
	require.Equal(t, []command.ProductQuantity{
		{ProductID: evt.Items[0].ProductID.String(), Quantity: 7},
		{ProductID: evt.Items[1].ProductID.String(), Quantity: 3},
	}, got.Expected)
}

func TestGoodsReceiptRecorded_MapsTheEventToTheReceiveCommand(t *testing.T) {
	t.Parallel()
	rec := &recorder[command.ReceiveGoodsReceiptCommand]{}
	sub := subscribers.NewGoodsReceiptRecordedSubscriber(rec)
	mfg, exp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)
	evt := &purchaseevents.GoodsReceiptRecordedV1{
		ReceiptID: uuid.New(), Number: "GRN-0007", SupplierID: uuid.New(), RecordedByMembership: uuid.New(), TenantIDClaim: uuid.New(),
		Lines: []purchaseevents.RecordedReceiptLine{
			{LineNo: 1, ProductID: uuid.New(), BatchNumber: "LOT-1", ManufactureDate: mfg, ExpiryDate: exp, ManufacturerName: "Sun",
				ManufacturingLicenceNumber: "ML-1", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10},
			{LineNo: 2, ProductID: uuid.New(), BatchNumber: "LOT-2", ExpiryDate: exp, MRPPaise: 500, LandedRatePaise: 300, Quantity: 2},
		},
	}

	require.NoError(t, sub.Handle(t.Context(), evt))

	require.Len(t, rec.got, 1)
	got := rec.got[0]
	require.Equal(t, evt.TenantIDClaim.String(), got.TenantID.String())
	require.Equal(t, evt.ReceiptID, got.RequestID)
	require.Equal(t, "GRN-0007", got.Reference)
	require.Equal(t, evt.RecordedByMembership.String(), got.Actor.String())
	require.Len(t, got.Lines, 2)
	require.Equal(t, command.ReceiptStockLine{LineNo: 1, ProductID: product.ID(evt.Lines[0].ProductID.String()), BatchNumber: "LOT-1", ManufactureDate: mfg, ExpiryDate: exp,
		ManufacturerName: "Sun", ManufacturingLicenceNumber: "ML-1", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10}, got.Lines[0])
	require.Equal(t, command.ReceiptStockLine{LineNo: 2, ProductID: product.ID(evt.Lines[1].ProductID.String()), BatchNumber: "LOT-2", ExpiryDate: exp,
		MRPPaise: 500, LandedRatePaise: 300, Quantity: 2}, got.Lines[1])
}

func TestDebitNoteRecorded_MapsTheEventToTheReturnCommand(t *testing.T) {
	t.Parallel()
	rec := &recorder[command.ReturnDebitNoteGoodsCommand]{}
	sub := subscribers.NewDebitNoteRecordedSubscriber(rec)
	evt := &purchaseevents.DebitNoteRecordedV1{
		NoteID: uuid.New(), Number: "DN-0003", SupplierID: uuid.New(), RecordedByMembership: uuid.New(), TenantIDClaim: uuid.New(),
		Returns: []purchaseevents.RecordedReturn{{BatchID: uuid.New(), Quantity: 5}, {BatchID: uuid.New(), Quantity: 9}},
	}

	require.NoError(t, sub.Handle(t.Context(), evt))

	require.Len(t, rec.got, 1)
	got := rec.got[0]
	require.Equal(t, evt.TenantIDClaim.String(), got.TenantID.String())
	require.Equal(t, evt.NoteID, got.RequestID)
	require.Equal(t, "DN-0003", got.Reference)
	require.Equal(t, evt.RecordedByMembership.String(), got.Actor.String())
	require.Equal(t, []command.BatchQuantity{
		{BatchID: batch.ID(evt.Returns[0].BatchID.String()), Quantity: 5},
		{BatchID: batch.ID(evt.Returns[1].BatchID.String()), Quantity: 9},
	}, got.Returns)
}

func TestStockRequestAbandoned_MapsTheEventToTheAbandonCommand(t *testing.T) {
	t.Parallel()
	rec := &recorder[command.AbandonStockRequestCommand]{}
	sub := subscribers.NewStockRequestAbandonedSubscriber(rec)
	evt := &purchaseevents.StockRequestAbandonedV1{
		RequestID: uuid.New(), Kind: purchaseevents.AbandonedMakerReturn, SourceID: uuid.New(), AbandonedByMembership: uuid.New(), TenantIDClaim: uuid.New(),
	}

	require.NoError(t, sub.Handle(t.Context(), evt))

	require.Len(t, rec.got, 1)
	got := rec.got[0]
	require.Equal(t, evt.TenantIDClaim.String(), got.TenantID.String())
	require.Equal(t, evt.RequestID, got.RequestID)
	require.Equal(t, stockrequest.KindMakerReturn, got.Kind)
	require.Equal(t, evt.SourceID.String(), got.SourceID)
	require.Equal(t, evt.AbandonedByMembership.String(), got.Actor.String())
}

func TestSalesReturnReversalAbandoned_MapsTheEventToTheAbandonCommand(t *testing.T) {
	t.Parallel()
	rec := &recorder[command.AbandonStockRequestCommand]{}
	sub := subscribers.NewSalesReturnReversalAbandonedSubscriber(rec)
	evt := &ordersevents.SalesReturnReversalAbandonedV1{
		TenantIDClaim: uuid.New(), RequestID: uuid.NewString(), CreditNoteID: uuid.NewString(), AbandonedByMembershipID: uuid.NewString(),
	}

	require.NoError(t, sub.Handle(t.Context(), evt))

	require.Len(t, rec.got, 1)
	got := rec.got[0]
	require.Equal(t, evt.TenantIDClaim.String(), got.TenantID.String())
	require.Equal(t, evt.RequestID, got.RequestID.String())
	require.Equal(t, stockrequest.KindCustomerReturnReversal, got.Kind)
	require.Equal(t, evt.CreditNoteID, got.SourceID)
	require.Equal(t, evt.AbandonedByMembershipID, got.Actor.String())
	err := sub.Handle(t.Context(), &ordersevents.SalesReturnReversalAbandonedV1{TenantIDClaim: uuid.New(), RequestID: "x"})
	require.True(t, messaging.IsNonRetryable(err), "a request id that is no id cannot be retried into one")
}

func TestStockRequestSubscribers_AFaultIsReturnedForRetry(t *testing.T) {
	t.Parallel()
	boom := context.DeadlineExceeded
	rec := &recorder[command.ShipOrderForDispatchCommand]{err: boom}
	err := subscribers.NewOrderDispatchStartedSubscriber(rec).Handle(t.Context(), &ordersevents.OrderDispatchStartedV1{
		AttemptID: uuid.New(), TenantIDClaim: uuid.New(), RequestedByMembership: uuid.New(),
	})
	require.ErrorIs(t, err, boom)
	require.False(t, messaging.IsNonRetryable(err))
}

func TestStockRequestSubscribers_AMalformedRequestIsNotRetried(t *testing.T) {
	t.Parallel()
	tid, who := uuid.New(), uuid.New()
	ship := &recorder[command.ShipOrderForDispatchCommand]{}
	recv := &recorder[command.ReceiveGoodsReceiptCommand]{}
	ret := &recorder[command.ReturnDebitNoteGoodsCommand]{}
	for name, err := range map[string]error{
		"dispatch without an attempt id": subscribers.NewOrderDispatchStartedSubscriber(ship).Handle(t.Context(),
			&ordersevents.OrderDispatchStartedV1{OrderID: uuid.New(), RequestedByMembership: who, TenantIDClaim: tid}),
		"dispatch without a member": subscribers.NewOrderDispatchStartedSubscriber(ship).Handle(t.Context(),
			&ordersevents.OrderDispatchStartedV1{OrderID: uuid.New(), AttemptID: uuid.New(), TenantIDClaim: tid}),
		"receipt without an id": subscribers.NewGoodsReceiptRecordedSubscriber(recv).Handle(t.Context(),
			&purchaseevents.GoodsReceiptRecordedV1{RecordedByMembership: who, TenantIDClaim: tid}),
		"note without a member": subscribers.NewDebitNoteRecordedSubscriber(ret).Handle(t.Context(),
			&purchaseevents.DebitNoteRecordedV1{NoteID: uuid.New(), TenantIDClaim: tid}),
		"abandonment without a member": subscribers.NewStockRequestAbandonedSubscriber(&recorder[command.AbandonStockRequestCommand]{}).Handle(t.Context(),
			&purchaseevents.StockRequestAbandonedV1{RequestID: uuid.New(), TenantIDClaim: tid}),
		"note without a company": subscribers.NewDebitNoteRecordedSubscriber(ret).Handle(t.Context(),
			&purchaseevents.DebitNoteRecordedV1{NoteID: uuid.New(), RecordedByMembership: who}),
	} {
		require.Error(t, err, name)
		require.True(t, messaging.IsNonRetryable(err), "%s: retrying cannot make it well-formed", name)
	}
	require.Empty(t, ship.got)
	require.Empty(t, recv.got)
	require.Empty(t, ret.got)
}

// Review G2c B2, G2d B3: reserve is never replayed automatically (a late reserve on a
// cancelled order holds stock for good), so its dead letters wait for a person; there is no
// consume handler any more (ADR 0086). The release is replayed: cancellation is terminal and a release
// only drains what is still held. The policy replica opts in too (newer version only), and so do the three saga requests: the request ledger
// decides each once, so a late run answers again or decides what nothing had. Apply credit plan 2 T8 (F6, F12): the
// release of an order sent back to quotation is replayed too, once it voids the reserve it names (a late reserve then
// finds its request decided and holds nothing).
func TestHandlers_OnlyThePolicyReplicaTheReleasesTheReleasedRowsAndTheSagaRequestsAreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.Handlers(
		&subscribers.ReserveStockSubscriber{}, &subscribers.ReleaseStockSubscriber{}, &subscribers.PolicyChangedSubscriber{}, &subscribers.HeldRowsReleasedSubscriber{},
		&subscribers.OrderDispatchStartedSubscriber{}, &subscribers.GoodsReceiptRecordedSubscriber{}, &subscribers.DebitNoteRecordedSubscriber{}, &subscribers.DebitNoteCancelledSubscriber{}, &subscribers.GoodsReceiptCancelRequestedSubscriber{}, &subscribers.SalesReturnRequestedSubscriber{}, &subscribers.SalesReturnReversalRequestedSubscriber{}, &subscribers.StockRequestAbandonedSubscriber{}, &subscribers.SalesReturnReversalAbandonedSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerPolicyChanged, subscribers.HandlerPolicyRepublished, subscribers.HandlerReleaseStock, subscribers.HandlerReleaseOnOrderReopened,
			subscribers.HandlerHeldRowsReleased, subscribers.HandlerOrderDispatchStarted, subscribers.HandlerGoodsReceiptRecorded, subscribers.HandlerDebitNoteRecorded,
			subscribers.HandlerDebitNoteCancelled,
			subscribers.HandlerGoodsReceiptCancelRequested, subscribers.HandlerSalesReturnRequested, subscribers.HandlerSalesReturnReversalRequested, subscribers.HandlerStockRequestAbandoned,
			subscribers.HandlerSalesReturnReversalAbandoned},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "inventory.subscribers.ReleaseOnOrderReopened", subscribers.HandlerReleaseOnOrderReopened)
}
