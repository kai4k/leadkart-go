package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
)

func TestReceiveCustomerReturn_ByConditionAndOnce(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-RET-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 40)
	h := command.NewReceiveCustomerReturnHandler(&fakeTenantUoW{}, stockrequesttest.NewFakeRepository(), batches, movements, fixedClock, testNewMovementID)
	cmd := command.ReceiveCustomerReturnCommand{
		TenantID: p.TenantID(), CreditNoteID: uuid.New(), Number: "CN/26-27/00001", Actor: actor,
		Lines: []command.CustomerReturnLine{
			{BatchID: b.ID(), Quantity: 5, Condition: "saleable"},
			{BatchID: b.ID(), Quantity: 3, Condition: "damaged"},
		},
	}

	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd), "a redelivery")

	require.EqualValues(t, 48, b.QuantityOnHand())
	require.EqualValues(t, 3, b.QuantityQuarantined())
	require.Equal(t, 1, countMovements(movements, batch.MovementCustomerReturn))
	require.Equal(t, 1, countMovements(movements, batch.MovementCustomerReturnQuarantine))
}
