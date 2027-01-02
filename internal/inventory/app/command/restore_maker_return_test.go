package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
)

// A cancelled debit note's units come back quarantined, once.
func TestRestoreMakerReturn_TakesTheUnitsBackOnce(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-DNC-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 40)
	h := command.NewRestoreMakerReturnHandler(&fakeTenantUoW{}, stockrequesttest.NewFakeRepository(), batches, movements, fixedClock, testNewMovementID)
	cmd := command.RestoreMakerReturnCommand{
		TenantID: p.TenantID(), NoteID: uuid.New(), Reference: "DN/26-27/00001", Actor: actor,
		Returns: []command.BatchQuantity{{BatchID: b.ID(), Quantity: 5}},
	}

	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd), "a redelivery")

	require.EqualValues(t, 45, b.QuantityOnHand())
	require.EqualValues(t, 5, b.QuantityQuarantined())
	require.Equal(t, 1, countMovements(movements, batch.MovementMakerReturnReversal))
}
