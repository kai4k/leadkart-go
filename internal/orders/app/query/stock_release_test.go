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

// Apply credit plan 2 T8 (ADR 0086 §5): an order waiting for its stock release shows the wait on its read, and reads
// stalled once the wait passes messaging.SagaStalled; it never times out. An order with no wait shows none.
func TestGetOrder_ShowsAPendingStockReleaseAndWhenItStalls(t *testing.T) {
	t.Parallel()
	lead := "0190a000-0000-7000-8000-0000000000b1"
	repo, id := newScopedOrder(t, lead)
	all := scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true})
	leads := &leadsFake{assignee: map[string]string{lead: scopeMe}}
	reopenedAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

	read := func(at time.Time) *query.OrderView {
		v, err := query.NewGetOrderHandler(repo, leads, query.WithClock(func() time.Time { return at })).
			Handle(t.Context(), query.GetOrderQuery{TenantID: scopeTenant, OrderID: id, Scope: all})
		require.NoError(t, err)
		return v
	}
	require.Nil(t, read(reopenedAt).StockRelease, "no release is waited for")

	token := order.TokenRef{Kind: order.TokenReceipt, ID: ids.NewV7().String()}
	require.NoError(t, repo.UpdateByID(t.Context(), scopeTenant, id, func(o *order.Order) (bool, error) {
		if err := o.RecordToken(token, scopeMe, reopenedAt); err != nil {
			return false, err
		}
		if err := o.Confirm(order.ConfirmInput{Actor: scopeMe, Now: reopenedAt, ReservationRequestID: ids.NewV7().String()}); err != nil {
			return false, err
		}
		return o.ReturnToQuotation(token, ids.NewV7().String(), scopeMe, reopenedAt)
	}))

	waiting := read(reopenedAt.Add(time.Minute)).StockRelease
	require.NotNil(t, waiting)
	require.Equal(t, reopenedAt, waiting.RequestedAt)
	require.False(t, waiting.Stalled)

	stalled := read(reopenedAt.Add(messaging.SagaStallAfter)).StockRelease
	require.NotNil(t, stalled)
	require.True(t, stalled.Stalled)
}

// Task 8 review minor 6 (controller ruling): the order list row carries the stock release too, read from the order row
// (no join), and reads stalled by the list's clock, so a stalled release is visible in the list.
func TestListOrders_ARowShowsItsStockReleaseAndWhenItStalls(t *testing.T) {
	t.Parallel()
	requestedAt := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	rows := orderViews(2)
	list := func(at time.Time) []query.OrderView {
		r := &fakeOrderReader{rows: append([]query.OrderView(nil), rows...)}
		r.rows[0].StockRelease = &query.StockReleaseView{RequestedAt: requestedAt}
		page, err := query.NewListOrdersPageHandler(r, noLeads, query.WithClock(func() time.Time { return at })).
			Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", PageSize: 10, Scope: leadscope.All()})
		require.NoError(t, err)
		return page.Items
	}

	waiting := list(requestedAt.Add(time.Minute))
	require.NotNil(t, waiting[0].StockRelease)
	require.Equal(t, requestedAt, waiting[0].StockRelease.RequestedAt)
	require.False(t, waiting[0].StockRelease.Stalled)
	require.Nil(t, waiting[1].StockRelease, "an order with no wait shows none")

	stalled := list(requestedAt.Add(messaging.SagaStallAfter))
	require.True(t, stalled[0].StockRelease.Stalled, "the list reads stalled as the single read does")
}
