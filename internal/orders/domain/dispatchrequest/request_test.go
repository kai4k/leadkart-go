package dispatchrequest_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

var now = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func input() dispatchrequest.Input {
	return dispatchrequest.Input{
		ID: dispatchrequest.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()),
		OrderID: order.ID(ids.NewV7().String()), ConsignmentNoteID: ids.NewV7().String(),
		Items:       []dispatchrequest.Item{{ProductID: ids.NewV7().String(), Quantity: 5}},
		RequestedBy: membership.ID(ids.NewV7().String()), Now: now,
	}
}

func TestNewStartedAndNewRefused(t *testing.T) {
	t.Parallel()
	in := input()
	r, err := dispatchrequest.NewStarted(in)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusStarted, r.Status())
	require.Equal(t, in.Items, r.Items())
	require.Nil(t, r.DecidedAt())

	rf, err := dispatchrequest.NewRefused(input(), "order_not_invoiced")
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusRefused, rf.Status())
	require.Equal(t, "order_not_invoiced", rf.Reason())
	require.NotNil(t, rf.DecidedAt())

	_, err = dispatchrequest.NewRefused(input(), " ")
	require.ErrorIs(t, err, dispatchrequest.ErrInvalid)
	_, err = dispatchrequest.NewStarted(dispatchrequest.Input{})
	require.ErrorIs(t, err, dispatchrequest.ErrInvalid)
	noItems := input()
	noItems.Items = nil
	_, err = dispatchrequest.NewStarted(noItems)
	require.ErrorIs(t, err, dispatchrequest.ErrInvalid)
	// a refused request needs no items (the order may not exist)
	_, err = dispatchrequest.NewRefused(noItems, "order_not_invoiced")
	require.NoError(t, err)
}

func TestMarkDispatchedAndMarkRefused(t *testing.T) {
	t.Parallel()
	later := now.Add(time.Minute)

	r, _ := dispatchrequest.NewStarted(input())
	require.NoError(t, r.MarkDispatched(later))
	require.Equal(t, dispatchrequest.StatusDispatched, r.Status())
	require.True(t, r.DecidedAt().Equal(later))
	require.NoError(t, r.MarkDispatched(later.Add(time.Hour)), "idempotent on self")
	require.True(t, r.DecidedAt().Equal(later), "the first decision time stays")
	require.ErrorIs(t, r.MarkRefused("order_stock_mismatch", later), dispatchrequest.ErrInvalidTransition)

	r, _ = dispatchrequest.NewStarted(input())
	require.NoError(t, r.MarkRefused("order_stock_expired", later))
	require.Equal(t, dispatchrequest.StatusRefused, r.Status())
	require.Equal(t, "order_stock_expired", r.Reason())
	require.NoError(t, r.MarkRefused("order_stock_expired", later), "idempotent on self")
	require.ErrorIs(t, r.MarkDispatched(later), dispatchrequest.ErrInvalidTransition)

	r, _ = dispatchrequest.NewStarted(input())
	require.ErrorIs(t, r.MarkRefused("", later), dispatchrequest.ErrInvalid)
}
