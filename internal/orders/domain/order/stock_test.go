package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// confirmedUnder is a confirmed order waiting for Inventory's answer to request.
func confirmedUnder(t *testing.T, request string) *order.Order {
	t.Helper()
	o := tokenOrderAt(t, order.StateTokenPaid, receiptRef(), "")
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: memberid.ID(ids.NewV7().String()), Now: fixedNow(), ReservationRequestID: request}))
	_ = o.PullEvents()
	return o
}

func shortLine() []order.Shortfall {
	return []order.Shortfall{{ProductID: ids.NewV7().String(), RequestedQuantity: 10, AvailableQuantity: 4}}
}

func TestOrder_StockStateFollowsItsRequest(t *testing.T) {
	t.Parallel()
	request := ids.NewV7().String()
	later := fixedNow().Add(time.Minute)

	o := confirmedUnder(t, request)
	require.Equal(t, order.StockAwaiting, o.StockState())
	require.Equal(t, fixedNow(), *o.StockRequestedAt())
	require.NotEmpty(t, o.StockRequestedBy())

	require.False(t, o.StockReserved(ids.NewV7().String(), later), "another request's answer")
	require.True(t, o.StockReserved(request, later))
	require.Equal(t, order.StockHeld, o.StockState())
	require.False(t, o.StockReserved(request, later), "answered already")
	require.False(t, o.StockShort(request, shortLine(), nil, later), "a held order is not turned short")

	short := confirmedUnder(t, request)
	lines, gap := shortLine(), &order.StockGap{BatchID: ids.NewV7().String(), BatchNumber: "LOT-1", Field: "mrp_paise"}
	require.False(t, short.StockShort(ids.NewV7().String(), lines, gap, later))
	require.True(t, short.StockShort(request, lines, gap, later))
	require.Equal(t, order.StockShort, short.StockState())
	require.Equal(t, lines, short.StockShortfalls())
	require.Equal(t, gap, short.StockGap())
	require.False(t, short.StockShort(request, lines, gap, later))
	require.False(t, short.StockReserved(request, later))
}

func TestOrder_ReturnToQuotationClearsTheStockState(t *testing.T) {
	t.Parallel()
	ref, request := receiptRef(), ids.NewV7().String()
	o := tokenOrderAt(t, order.StateConfirmed, ref, request)
	require.True(t, o.StockShort(request, shortLine(), nil, fixedNow()))

	moved, err := o.ReturnToQuotation(ref, ids.NewV7().String(), memberid.ID(ids.NewV7().String()), fixedNow().Add(time.Hour))

	require.NoError(t, err)
	require.True(t, moved)
	requireNoStock(t, o)
}

func TestOrder_CancelClearsAnUnansweredStockState(t *testing.T) {
	t.Parallel()
	request := ids.NewV7().String()
	o := confirmedUnder(t, request)

	require.NoError(t, o.Cancel("x", "", nil, memberid.ID(ids.NewV7().String()), "", fixedNow()))

	requireNoStock(t, o)
	require.False(t, o.StockReserved(request, fixedNow()), "a late answer finds a cancelled order")
}

func requireNoStock(t *testing.T, o *order.Order) {
	t.Helper()
	require.Equal(t, order.StockNone, o.StockState())
	require.Nil(t, o.StockRequestedAt())
	require.Empty(t, o.StockRequestedBy())
	require.Empty(t, o.StockShortfalls())
	require.Nil(t, o.StockGap())
}

// try-again: stock_reservation
func TestOrder_RetryReservation(t *testing.T) {
	t.Parallel()
	request, next, actor := ids.NewV7().String(), ids.NewV7().String(), memberid.ID(ids.NewV7().String())
	later := fixedNow().Add(time.Hour)
	o := confirmedUnder(t, request)
	require.NoError(t, o.RetryReservation(next, actor, later, false), "awaiting")
	require.Equal(t, request, o.ReservationRequestID(), "an unanswered request is sent again, not replaced")
	require.Len(t, o.PullEvents(), 1)
	require.True(t, o.StockShort(request, shortLine(), nil, fixedNow()))
	require.ErrorIs(t, o.RetryReservation("", actor, later, false), order.ErrInvalid)
	require.Empty(t, o.PullEvents())

	require.NoError(t, o.RetryReservation(next, actor, later, false))

	require.Equal(t, order.StockAwaiting, o.StockState())
	require.Equal(t, next, o.ReservationRequestID())
	require.Equal(t, later, *o.StockRequestedAt())
	require.Equal(t, actor, o.StockRequestedBy())
	require.Empty(t, o.StockShortfalls())
	require.Equal(t, []order.Event{order.ReservationRetriedEvent{
		OrderID: o.ID(), TenantID: o.TenantID(), ReservationRequestID: next, Items: o.ConfirmedItems(),
		RetriedBy: actor, RetriedAt: later,
	}}, o.PullEvents())
	require.False(t, o.StockReserved(request, later), "the first request's late answer")
	require.True(t, o.StockReserved(next, later))
	require.ErrorIs(t, o.RetryReservation(ids.NewV7().String(), actor, later, false), order.ErrStockNotShort, "held stock is not asked for again")
}

// Held stock that may no longer be sold is asked for again under a new request, packed or not.
func TestOrder_RetryReservation_ReplacesUnsellableHeldStock(t *testing.T) {
	t.Parallel()
	request, next, last, actor := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String(), memberid.ID(ids.NewV7().String())
	o := confirmedUnder(t, request)
	require.True(t, o.StockReserved(request, fixedNow()))
	require.NoError(t, o.MarkPacked(actor, fixedNow()))
	require.ErrorIs(t, o.RetryReservation(next, actor, fixedNow(), false), order.ErrStockNotShort, "sellable held stock")

	require.NoError(t, o.RetryReservation(next, actor, fixedNow(), true))

	require.Equal(t, order.StatePacked, o.State())
	require.Equal(t, order.StockAwaiting, o.StockState())
	require.Equal(t, next, o.ReservationRequestID())
	require.True(t, o.StockShort(next, shortLine(), nil, fixedNow()))
	require.NoError(t, o.RetryReservation(last, actor, fixedNow(), false), "a packed order that fell short asks again")
	require.Equal(t, last, o.ReservationRequestID())
}

func TestOrder_PacksOnlyWithItsStockHeld(t *testing.T) {
	t.Parallel()
	request, actor := ids.NewV7().String(), memberid.ID(ids.NewV7().String())
	o := confirmedUnder(t, request)

	require.ErrorIs(t, o.MarkPacked(actor, fixedNow()), order.ErrStockNotHeld, "awaiting")
	require.True(t, o.StockShort(request, shortLine(), nil, fixedNow()))
	require.ErrorIs(t, o.MarkPacked(actor, fixedNow()), order.ErrStockNotHeld, "short")
	require.Equal(t, order.StateConfirmed, o.State())

	held := confirmedUnder(t, request)
	require.True(t, held.StockReserved(request, fixedNow()))
	require.NoError(t, held.MarkPacked(actor, fixedNow()))
	require.Equal(t, order.StatePacked, held.State())
	require.NoError(t, held.MarkPacked(actor, fixedNow()), "a pack again stays a no-op")
}
