package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

func TestReverseCustomerReturn_TakesBackWhatTheNoteBroughtOnce(t *testing.T) {
	t.Parallel()
	batches, movements, requests := newFakeBatchRepo(), newFakeMovementRepo(), stockrequesttest.NewFakeRepository()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-REV-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 40)
	outbox := &fakeEnqueuer{}
	lines := []command.CustomerReturnLine{
		{BatchID: b.ID(), Quantity: 5, Condition: "saleable"},
		{BatchID: b.ID(), Quantity: 3, Condition: "damaged"},
	}
	note := uuid.New()
	receive := command.NewReceiveCustomerReturnHandler(&fakeTenantUoW{}, requests, batches, movements, &fakeEnqueuer{}, fixedClock, testNewMovementID)
	require.NoError(t, receive.Handle(t.Context(), command.ReceiveCustomerReturnCommand{
		TenantID: p.TenantID(), CreditNoteID: note, Number: "CN/26-27/00001", Actor: actor, Lines: lines,
	}))
	h := command.NewReverseCustomerReturnHandler(&fakeTenantUoW{}, requests, batches, movements, outbox, fixedClock, testNewMovementID)
	cmd := command.ReverseCustomerReturnCommand{
		TenantID: p.TenantID(), RequestID: uuid.New(), CreditNoteID: note, Number: "DBN/26-27/00001", Actor: actor, Lines: lines,
	}

	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd), "a redelivery")

	require.Len(t, outbox.events, 2)
	for _, e := range outbox.events {
		got, ok := e.(integrationevents.CustomerReturnReversedV1)
		require.True(t, ok, "%T", e)
		require.Equal(t, cmd.RequestID, got.RequestID)
		require.Equal(t, note, got.CreditNoteID)
	}
	require.EqualValues(t, 40, b.QuantityOnHand())
	require.EqualValues(t, 0, b.QuantityQuarantined())
	require.Equal(t, 1, countMovements(movements, batch.MovementCustomerReturnReversal))
	require.Equal(t, 1, countMovements(movements, batch.MovementCustomerReturnQuarantineReversal))
}

func TestReverseCustomerReturn_RefusedWhenTheGoodsMovedOn(t *testing.T) {
	t.Parallel()
	batches, movements, requests := newFakeBatchRepo(), newFakeMovementRepo(), stockrequesttest.NewFakeRepository()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-REV-2")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 40)
	note := uuid.New()
	lines := []command.CustomerReturnLine{{BatchID: b.ID(), Quantity: 5, Condition: "saleable"}}
	receive := command.NewReceiveCustomerReturnHandler(&fakeTenantUoW{}, requests, batches, movements, &fakeEnqueuer{}, fixedClock, testNewMovementID)
	require.NoError(t, receive.Handle(t.Context(), command.ReceiveCustomerReturnCommand{
		TenantID: p.TenantID(), CreditNoteID: note, Number: "CN/26-27/00002", Actor: actor, Lines: lines,
	}))
	require.NoError(t, b.ApplyMovement(batch.MovementOutbound, 41, fixedClock(), fixedClock()))
	outbox := &fakeEnqueuer{}
	h := command.NewReverseCustomerReturnHandler(&fakeTenantUoW{}, requests, batches, movements, outbox, fixedClock, testNewMovementID)

	require.NoError(t, h.Handle(t.Context(), command.ReverseCustomerReturnCommand{
		TenantID: p.TenantID(), RequestID: uuid.New(), CreditNoteID: note, Number: "DBN/26-27/00002", Actor: actor, Lines: lines,
	}))

	require.Len(t, outbox.events, 1)
	got, ok := outbox.events[0].(integrationevents.CustomerReturnReversalRefusedV1)
	require.True(t, ok, "%T", outbox.events[0])
	require.Equal(t, "stock_moved", got.Reason)
	require.EqualValues(t, 1, got.ShortQty)
	require.EqualValues(t, 4, b.QuantityOnHand())
	require.Equal(t, 0, countMovements(movements, batch.MovementCustomerReturnReversal))
}
