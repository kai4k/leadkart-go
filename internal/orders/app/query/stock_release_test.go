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
		if err := o.Confirm(scopeMe, reopenedAt, ids.NewV7().String()); err != nil {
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
