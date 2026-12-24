package dispatchrequest_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

var now = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func input() dispatchrequest.Input {
	return dispatchrequest.Input{
		ID: dispatchrequest.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
		OrderID: order.ID(ids.NewV7().String()), ConsignmentNoteID: ids.NewV7().String(),
		Items:       []dispatchrequest.Item{{ProductID: ids.NewV7().String(), Quantity: 5}},
		RequestedBy: memberid.ID(ids.NewV7().String()), Now: now,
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

	rf, err := dispatchrequest.NewRefused(input(), dispatchrequest.ReasonOrderNotInvoiced)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusRefused, rf.Status())
	require.Equal(t, dispatchrequest.ReasonOrderNotInvoiced, rf.Reason())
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
	_, err = dispatchrequest.NewRefused(noItems, dispatchrequest.ReasonOrderNotInvoiced)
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
	require.ErrorIs(t, r.MarkRefused(dispatchrequest.ReasonOrderStockMismatch, later), dispatchrequest.ErrInvalidTransition)

	r, _ = dispatchrequest.NewStarted(input())
	require.NoError(t, r.MarkRefused(dispatchrequest.ReasonOrderStockExpired, later))
	require.Equal(t, dispatchrequest.StatusRefused, r.Status())
	require.Equal(t, dispatchrequest.ReasonOrderStockExpired, r.Reason())
	require.NoError(t, r.MarkRefused(dispatchrequest.ReasonOrderStockExpired, later), "idempotent on self")
	require.ErrorIs(t, r.MarkDispatched(later), dispatchrequest.ErrInvalidTransition)

	r, _ = dispatchrequest.NewStarted(input())
	require.ErrorIs(t, r.MarkRefused("", later), dispatchrequest.ErrInvalid)
}

// The refusal reasons are a closed list: Orders' three codes and Inventory's, as the wire strings.
func TestReason_IsAClosedList(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"order_not_invoiced", "order_not_dispatchable", "order_stock_mismatch", "order_stock_not_held", "order_stock_expired",
	} {
		r, err := dispatchrequest.ParseReason(s)
		require.NoError(t, err, s)
		require.Equal(t, s, r.String())
		require.True(t, r.IsValid())
	}
	for _, s := range []string{"", "batch_conflict", "Order_Not_Invoiced", " order_not_invoiced"} {
		_, err := dispatchrequest.ParseReason(s)
		require.ErrorIs(t, err, dispatchrequest.ErrInvalid, "%q", s)
	}

	_, err := dispatchrequest.NewRefused(input(), "made_up")
	require.ErrorIs(t, err, dispatchrequest.ErrInvalid)
	r, _ := dispatchrequest.NewStarted(input())
	require.ErrorIs(t, r.MarkRefused("made_up", now), dispatchrequest.ErrInvalid)
	require.Equal(t, dispatchrequest.StatusStarted, r.Status(), "an unknown reason changes nothing")
}

func TestNew_RequiresItsFacts(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*dispatchrequest.Input){
		"attempt id":       func(in *dispatchrequest.Input) { in.ID = "" },
		"tenant":           func(in *dispatchrequest.Input) { in.TenantID = "" },
		"order":            func(in *dispatchrequest.Input) { in.OrderID = "" },
		"consignment note": func(in *dispatchrequest.Input) { in.ConsignmentNoteID = " " },
		"requester":        func(in *dispatchrequest.Input) { in.RequestedBy = "" },
		"time":             func(in *dispatchrequest.Input) { in.Now = time.Time{} },
	} {
		in := input()
		edit(&in)
		_, err := dispatchrequest.NewStarted(in)
		require.ErrorIs(t, err, dispatchrequest.ErrInvalid, name)
		_, err = dispatchrequest.NewRefused(in, dispatchrequest.ReasonOrderNotInvoiced)
		require.ErrorIs(t, err, dispatchrequest.ErrInvalid, name)
	}
}
