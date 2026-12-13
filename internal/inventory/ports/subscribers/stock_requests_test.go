package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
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
