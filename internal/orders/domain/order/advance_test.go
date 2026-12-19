package order_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

func approvedOrder(t *testing.T) (*order.Order, membership.ID) {
	t.Helper()
	o, err := order.New(sampleNewInput(t))
	require.NoError(t, err)
	o.PullEvents()
	return o, membership.ID(ids.NewV7().String())
}

func confirmIn(actor membership.ID, required, paid int64, waive bool) order.ConfirmInput {
	return order.ConfirmInput{
		Actor: actor, Now: fixedNow().Add(2 * time.Hour), ReservationRequestID: ids.NewV7().String(),
		AdvanceRequiredPaise: required, AdvancePaidPaise: paid, Waive: waive,
	}
}

func TestOrder_ConfirmFromQuotationApprovedWhenNoAdvanceIsDue(t *testing.T) {
	t.Parallel()
	o, actor := approvedOrder(t)
	require.Nil(t, o.AdvanceRequiredPaise())

	require.NoError(t, o.Confirm(confirmIn(actor, 0, 0, false)))

	require.Equal(t, order.StateConfirmed, o.State())
	require.Equal(t, int64(0), *o.AdvanceRequiredPaise())
	require.False(t, o.AdvanceWaived())
	events := o.PullEvents()
	require.Len(t, events, 1)
	ev, ok := events[0].(order.AdvancedEvent)
	require.True(t, ok)
	require.Equal(t, order.StateQuotationApproved, ev.PriorState)
	require.Equal(t, order.StateConfirmed, ev.NewState)
}

func TestOrder_ConfirmRefusesAShortAdvance(t *testing.T) {
	t.Parallel()
	refuses := func(t *testing.T, o *order.Order, in order.ConfirmInput, want order.State) {
		t.Helper()
		err := o.Confirm(in)
		require.ErrorIs(t, err, order.ErrAdvanceNotMet)
		var short *order.AdvanceNotMetError
		require.ErrorAs(t, err, &short)
		require.Equal(t, in.AdvanceRequiredPaise, short.RequiredPaise)
		require.Equal(t, in.AdvancePaidPaise, short.PaidPaise)
		require.Equal(t, want, o.State())
		require.Nil(t, o.AdvanceRequiredPaise())
		require.Empty(t, o.PullEvents())
	}
	o, actor := approvedOrder(t)
	refuses(t, o, confirmIn(actor, 25000, 0, false), order.StateQuotationApproved)

	require.NoError(t, o.RecordToken(chequeRef(), actor, fixedNow().Add(time.Hour)))
	o.PullEvents()
	refuses(t, o, confirmIn(actor, 25000, 20000, false), order.StateTokenPaid)

	require.NoError(t, o.Confirm(confirmIn(actor, 25000, 25000, false)))
	require.Equal(t, int64(25000), *o.AdvanceRequiredPaise())
}

func TestOrder_ConfirmWaivesWithAnOverride(t *testing.T) {
	t.Parallel()
	o, actor := approvedOrder(t)
	require.ErrorIs(t, o.Confirm(confirmIn(actor, 25000, 0, true)), order.ErrInvalid, "a waiver needs a recorded override")
	require.Equal(t, order.StateQuotationApproved, o.State())

	require.NoError(t, o.RecordCreditOverride(actor, "old customer", fixedNow()))
	require.NoError(t, o.Confirm(confirmIn(actor, 25000, 0, true)))
	require.Equal(t, order.StateConfirmed, o.State())
	require.True(t, o.AdvanceWaived())
	require.Equal(t, int64(25000), *o.AdvanceRequiredPaise())
}

func TestOrder_ConfirmIgnoresAWaiverOfNothing(t *testing.T) {
	t.Parallel()
	o, actor := approvedOrder(t)
	require.NoError(t, o.RecordToken(chequeRef(), actor, fixedNow().Add(time.Hour)))

	require.NoError(t, o.Confirm(confirmIn(actor, 25000, 25000, true)))

	require.Equal(t, order.StateConfirmed, o.State())
	require.False(t, o.AdvanceWaived())
}

func TestOrder_ConfirmIsIdempotentOnConfirmed(t *testing.T) {
	t.Parallel()
	o, actor := approvedOrder(t)
	first := confirmIn(actor, 0, 0, false)
	require.NoError(t, o.Confirm(first))
	o.PullEvents()

	require.NoError(t, o.Confirm(confirmIn(actor, 25000, 0, false)))

	require.Equal(t, first.ReservationRequestID, o.ReservationRequestID())
	require.Equal(t, int64(0), *o.AdvanceRequiredPaise())
	require.Empty(t, o.PullEvents())
}

func TestOrder_ReturnToQuotationClearsTheAdvanceSnapshot(t *testing.T) {
	t.Parallel()
	o, actor := approvedOrder(t)
	ref := chequeRef()
	require.NoError(t, o.RecordToken(ref, actor, fixedNow().Add(time.Hour)))
	require.NoError(t, o.RecordCreditOverride(actor, "old customer", fixedNow()))
	require.NoError(t, o.Confirm(confirmIn(actor, 25000, 0, true)))

	moved, err := o.ReturnToQuotation(ref, ids.NewV7().String(), actor, fixedNow().Add(3*time.Hour))

	require.NoError(t, err)
	require.True(t, moved)
	require.Nil(t, o.AdvanceRequiredPaise())
	require.False(t, o.AdvanceWaived())
}
