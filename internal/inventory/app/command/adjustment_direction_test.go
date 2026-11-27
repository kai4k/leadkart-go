package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/sellability/sellabilitytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// C-6: an adjustment says which way it goes. Up adds the magnitude, down takes it away (under the same
// insufficient-stock rule as stock out), and a movement of any other type refuses a direction. The
// direction is the batch.Direction value object; its refusals are typed (RG2-M13), so the port maps them
// to the three codes without a second copy of the rule.
func TestLogStockMovement_AdjustmentDirection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		direction batch.Direction
		wantOnHand,
		wantLedger int64
		wantErr error
	}{
		{"up adds the count", batch.DirectionUp, 130, 30, nil},
		{"down takes it away", batch.DirectionDown, 70, -30, nil},
		{"a direction is required", "", 0, 0, batch.ErrDirectionRequired},
		{"an unknown direction is refused", "sideways", 0, 0, batch.ErrDirectionInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
			tid, actor := newTenantID(t), newMembershipID(t)
			p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ")
			b := seedBatch(t, batches, p, actor, "LOT-ADJ")
			require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
			_ = b.PullEvents()
			h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, sellabilitytest.Resolver(fixedNow), func() time.Time { return fixedNow }, testNewMovementID)

			out, err := h.Handle(t.Context(), command.LogStockMovementCommand{
				TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementAdjustment,
				Quantity: 30, Direction: tc.direction, Reason: "stock count",
			})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.ErrorIs(t, err, batch.ErrInvalid, "every direction refusal is also a validation error")
				require.Empty(t, movements.Movements)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantOnHand, out.QuantityOnHandAfter)
			for _, m := range movements.Movements {
				require.Equal(t, tc.wantLedger, m.Quantity(), "the ledger row carries the signed count")
				require.Equal(t, tc.direction, batch.DirectionOfLedger(batch.MovementAdjustment, m.Quantity()), "the read side derives the same direction")
			}
		})
	}
}

func TestLogStockMovement_AdjustmentDownBelowTheHeldUnitsIsInsufficientStock(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ2")
	b := seedBatch(t, batches, p, actor, "LOT-ADJ2")
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	_ = b.PullEvents()
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, sellabilitytest.Resolver(fixedNow), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementAdjustment,
		Quantity: 11, Direction: batch.DirectionDown, Reason: "recount",
	})
	require.ErrorIs(t, err, batch.ErrInsufficientStock)
}

func TestLogStockMovement_OtherTypesRefuseADirection(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ3")
	b := seedBatch(t, batches, p, actor, "LOT-ADJ3")
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, newFakeMovementRepo(), sellabilitytest.Resolver(fixedNow), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementInbound,
		Quantity: 5, Direction: batch.DirectionUp, Reason: "x",
	})
	require.ErrorIs(t, err, batch.ErrDirectionNotAllowed)
	require.Empty(t, batch.DirectionOfLedger(batch.MovementInbound, 5), "only an adjustment has a direction")
}
