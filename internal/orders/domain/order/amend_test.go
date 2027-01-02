package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func amendInput(items []quotation.LineItem) order.AmendInput {
	return order.AmendInput{
		Items: items, Actor: memberid.ID(ids.NewV7().String()), Now: fixedNow().Add(time.Hour),
		ReleaseRequestID: ids.NewV7().String(), TaxRule: gsttax.Sales{},
	}
}

func doubled(o *order.Order) []quotation.LineItem {
	items := o.ConfirmedItems()
	items[0].Quantity *= 2
	return items
}

func TestOrder_AmendBeforeConfirmChangesTheLinesAndTotalsOnly(t *testing.T) {
	t.Parallel()
	for _, state := range []order.State{order.StateQuotationApproved, order.StateTokenPaid} {
		o, err := order.New(sampleNewInput(t))
		require.NoError(t, err)
		if state == order.StateTokenPaid {
			o = tokenOrderAt(t, state, receiptRef(), "")
		}
		_ = o.PullEvents()
		before := o.SubtotalPaise()

		require.NoError(t, o.Amend(amendInput(doubled(o))))

		require.Equal(t, state, o.State())
		require.Greater(t, o.SubtotalPaise(), before)
		require.Equal(t, int32(2*sampleNewInput(t).ConfirmedItems[0].Quantity), o.ConfirmedItems()[0].Quantity)
		require.Empty(t, o.PullEvents())
	}
}

func TestOrder_AmendAfterConfirmReleasesTheStockAndWaitsForAReconfirm(t *testing.T) {
	t.Parallel()
	o := tokenOrderAt(t, order.StateTokenPaid, receiptRef(), "")
	reservation := ids.NewV7().String()
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: memberid.ID(ids.NewV7().String()), Now: fixedNow(), ReservationRequestID: reservation}))
	_ = o.PullEvents()
	in := amendInput(doubled(o))

	require.NoError(t, o.Amend(in))

	require.Equal(t, order.StateTokenPaid, o.State())
	require.Equal(t, in.Items, o.ConfirmedItems())
	require.Equal(t, []order.Event{order.ReopenedEvent{
		OrderID: o.ID(), TenantID: o.TenantID(), PriorState: order.StateConfirmed, ReservationRequestID: reservation,
		ReleaseRequestID: in.ReleaseRequestID, Reason: order.ReopenReasonAmended, ReopenedAt: in.Now, ReopenedByMembership: in.Actor,
	}}, o.PullEvents())
}

func TestOrder_AmendIsRefusedOncePackedAndForABackorderOrNoLines(t *testing.T) {
	t.Parallel()
	packed := tokenOrderAt(t, order.StatePacked, receiptRef(), ids.NewV7().String())
	require.ErrorIs(t, packed.Amend(amendInput(doubled(packed))), order.ErrInvalidTransition)

	short, _, _ := shortOrder(t, 5)
	child, err := short.ShipAvailable(order.ID(ids.NewV7().String()), 8, cutInput())
	require.NoError(t, err)
	require.ErrorIs(t, child.Amend(amendInput(doubled(child))), order.ErrInvalidTransition)

	open, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	require.ErrorIs(t, open.Amend(amendInput(nil)), order.ErrInvalid)
}
