package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// stockRead confirms a new order at askedAt, applies answer to it and returns its single read at a given time.
func stockRead(t *testing.T, askedAt time.Time, answer func(o *order.Order, requestID string)) func(at time.Time) *query.OrderView {
	t.Helper()
	lead := "0190a000-0000-7000-8000-0000000000b1"
	repo, id := newScopedOrder(t, lead)
	leads := &leadsFake{assignee: map[string]string{lead: scopeMe}}
	request := ids.NewV7().String()
	require.NoError(t, repo.UpdateByID(t.Context(), scopeTenant, id, func(o *order.Order) (bool, error) {
		token := order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}
		if err := o.RecordToken(token, scopeMe, askedAt); err != nil {
			return false, err
		}
		if err := o.Confirm(order.ConfirmInput{Actor: scopeMe, Now: askedAt, ReservationRequestID: request}); err != nil {
			return false, err
		}
		answer(o, request)
		return true, nil
	}))
	all := scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true})
	return func(at time.Time) *query.OrderView {
		v, err := query.NewGetOrderHandler(repo, leads, query.WithClock(func() time.Time { return at })).
			Handle(t.Context(), query.GetOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: all})
		require.NoError(t, err)
		return v
	}
}

// Sales rules W1: a short order's read says which of its own lines are short and by how much, and the batch Inventory
// named; it does not stall (Inventory has answered).
func TestOrderRead_StockShortNamesTheLines(t *testing.T) {
	t.Parallel()
	askedAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	var product string
	read := stockRead(t, askedAt, func(o *order.Order, requestID string) {
		product = o.ConfirmedItems()[0].ProductID
		require.True(t, o.StockShort(requestID, []order.Shortfall{{ProductID: product, RequestedQuantity: 10, AvailableQuantity: 4}},
			&order.StockGap{BatchID: "b-1", BatchNumber: "B7", Field: "mrp"}, askedAt))
	})

	v := read(askedAt.Add(time.Hour))
	require.Equal(t, "short", v.StockState)
	require.NotNil(t, v.Stock)
	require.Equal(t, "short", v.Stock.State)
	require.Equal(t, &askedAt, v.Stock.RequestedAt)
	require.False(t, v.Stock.Stalled)
	require.Equal(t, []query.StockShortfallView{{
		ProductID: product, SKU: v.Items[0].SKU, Description: v.Items[0].Description, RequestedQuantity: 10, AvailableQuantity: 4,
	}}, v.Stock.Shortfalls)
	require.Equal(t, &query.StockGapView{BatchID: "b-1", BatchNumber: "B7", Field: "mrp"}, v.Stock.Gap)
}

// An order whose reservation Inventory has not answered reads stalled once the wait passes messaging.SagaStallAfter.
func TestOrderRead_AwaitingStockStalls(t *testing.T) {
	t.Parallel()
	askedAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	read := stockRead(t, askedAt, func(*order.Order, string) {})

	fresh := read(askedAt.Add(time.Minute)).Stock
	require.Equal(t, "awaiting", fresh.State)
	require.False(t, fresh.Stalled)
	require.Empty(t, fresh.Shortfalls)
	require.NotNil(t, fresh.Shortfalls)

	require.True(t, read(askedAt.Add(max(6*time.Minute, messaging.SagaStallAfter))).Stock.Stalled)
}
