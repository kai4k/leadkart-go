package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// confirmedUnder is a confirmed order waiting for Inventory's answer to request.
func confirmedUnder(t *testing.T, request string) *order.Order {
	t.Helper()
	o := tokenOrderAt(t, order.StateTokenPaid, receiptRef(), "")
	require.NoError(t, o.Confirm(order.ConfirmInput{Actor: membership.ID(ids.NewV7().String()), Now: fixedNow(), ReservationRequestID: request}))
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

	moved, err := o.ReturnToQuotation(ref, ids.NewV7().String(), membership.ID(ids.NewV7().String()), fixedNow().Add(time.Hour))

	require.NoError(t, err)
	require.True(t, moved)
	requireNoStock(t, o)
}

func TestOrder_CancelClearsAnUnansweredStockState(t *testing.T) {
	t.Parallel()
	request := ids.NewV7().String()
	o := confirmedUnder(t, request)

	require.NoError(t, o.Cancel("x", "", nil, membership.ID(ids.NewV7().String()), "", fixedNow()))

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
