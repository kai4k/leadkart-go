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

func TestReceiveCustomerReturn_ByConditionAndOnce(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-RET-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 40)
	outbox := &fakeEnqueuer{}
	h := command.NewReceiveCustomerReturnHandler(&fakeTenantUoW{}, stockrequesttest.NewFakeRepository(), batches, movements, outbox, fixedClock, testNewMovementID)
	cmd := command.ReceiveCustomerReturnCommand{
		TenantID: p.TenantID(), CreditNoteID: uuid.New(), Number: "CN/26-27/00001", Actor: actor,
		Lines: []command.CustomerReturnLine{
			{BatchID: b.ID(), Quantity: 5, Condition: "saleable"},
			{BatchID: b.ID(), Quantity: 3, Condition: "damaged"},
		},
	}

	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd), "a redelivery")

	// every delivery is answered: Orders waits for the answer, and a resend must get one
	require.Len(t, outbox.events, 2)
	for _, e := range outbox.events {
		got, ok := e.(integrationevents.CustomerReturnReceivedV1)
		require.True(t, ok)
		require.Equal(t, cmd.CreditNoteID, got.CreditNoteID)
		require.Equal(t, cmd.TenantID.String(), got.TenantIDClaim.String())
	}
	require.EqualValues(t, 48, b.QuantityOnHand())
	require.EqualValues(t, 3, b.QuantityQuarantined())
	require.Equal(t, 1, countMovements(movements, batch.MovementCustomerReturn))
	require.Equal(t, 1, countMovements(movements, batch.MovementCustomerReturnQuarantine))
}
