package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// Dispatch can take a recorded delivery back. The two events may reach Orders in either order, so each carries
// its moment and the order converges on the later one.
func TestUndoDelivery(t *testing.T) {
	t.Parallel()
	actor := memberid.ID(ids.NewV7().String())
	delivered := fixedNow() // advanceTo stamps delivery at or after this
	corrected := delivered.Add(48 * time.Hour)
	again := corrected.Add(time.Hour)

	t.Run("a delivered or complete order is dispatched again", func(t *testing.T) {
		t.Parallel()
		for _, state := range []order.State{order.StateDelivered, order.StateComplete} {
			o := advanceTo(t, state)
			o.PullEvents()
			require.True(t, o.UndoDelivery(corrected))
			require.Equal(t, order.StateDispatched, o.State())
			require.Nil(t, o.DeliveredAt())
			require.Nil(t, o.CompletedAt())
			require.Empty(t, o.PullEvents(), "going back is not a dispatch")
		}
	})
	t.Run("the delivery it took back cannot arrive late", func(t *testing.T) {
		t.Parallel()
		o := advanceTo(t, order.StateDispatched)
		require.True(t, o.UndoDelivery(corrected))
		require.NoError(t, o.MarkDelivered(actor, delivered))
		require.Equal(t, order.StateDispatched, o.State())
		require.NoError(t, o.MarkDelivered(actor, again))
		require.Equal(t, order.StateDelivered, o.State())
	})
	t.Run("a later delivery survives the earlier correction", func(t *testing.T) {
		t.Parallel()
		o := advanceTo(t, order.StateDelivered)
		require.NoError(t, o.MarkDelivered(actor, again))
		require.True(t, again.Equal(*o.DeliveredAt()))
		require.True(t, o.UndoDelivery(corrected))
		require.Equal(t, order.StateDelivered, o.State())
	})
	t.Run("a redelivered correction changes nothing", func(t *testing.T) {
		t.Parallel()
		o := advanceTo(t, order.StateDelivered)
		require.True(t, o.UndoDelivery(corrected))
		require.NoError(t, o.MarkDelivered(actor, again))
		require.False(t, o.UndoDelivery(corrected))
		require.Equal(t, order.StateDelivered, o.State())
	})
}
