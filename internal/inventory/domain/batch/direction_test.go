package batch_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestDirection_CheckFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		direction batch.Direction
		movement  batch.MovementType
		want      error
	}{
		{"an adjustment may go up", batch.DirectionUp, batch.MovementAdjustment, nil},
		{"an adjustment may go down", batch.DirectionDown, batch.MovementAdjustment, nil},
		{"an adjustment needs a direction", "", batch.MovementAdjustment, batch.ErrDirectionRequired},
		{"an unknown direction is refused", "sideways", batch.MovementAdjustment, batch.ErrDirectionInvalid},
		{"other types carry none", "", batch.MovementInbound, nil},
		{"other types refuse one", batch.DirectionUp, batch.MovementInbound, batch.ErrDirectionNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.direction.CheckFor(tc.movement)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
			require.ErrorIs(t, err, batch.ErrInvalid)
		})
	}
}

func TestDirectionOfLedger_OnlyAnAdjustmentHasOne(t *testing.T) {
	t.Parallel()
	require.Equal(t, batch.DirectionUp, batch.DirectionOfLedger(batch.MovementAdjustment, 5))
	require.Equal(t, batch.DirectionDown, batch.DirectionOfLedger(batch.MovementAdjustment, -5))
	require.Empty(t, batch.DirectionOfLedger(batch.MovementInbound, 5))
}
