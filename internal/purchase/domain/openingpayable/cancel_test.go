package openingpayable_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

const canceller memberid.ID = "0193a1b2-0000-7000-8000-0000000000ee"

var cancelledAt = time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)

func TestCancel_AnUntouchedEntryStopsCounting(t *testing.T) {
	t.Parallel()
	for _, open := range []openingpayable.NewInput{input(open(250000)), input(open(-5000))} {
		o, err := openingpayable.New(open)
		require.NoError(t, err)
		o.PullEvents()

		changed, err := o.Cancel("  typed the wrong amount ", canceller, "", cancelledAt)

		require.NoError(t, err)
		require.True(t, changed)
		require.Zero(t, o.OutstandingPaise(), "nothing is owed or on account")
		require.Equal(t, open.OpenPaise, o.OpenPaise(), "the imported amount stays as history")
		require.Equal(t, "typed the wrong amount", o.CancelReason())
		require.Equal(t, cancelledAt, o.CancelledAt())
		require.Equal(t, canceller, o.CancelledBy())
		require.Equal(t, []openingpayable.Event{openingpayable.Cancelled{
			PayableID: o.ID(), TenantID: o.TenantID(), SupplierID: o.SupplierID(),
			OpenPaise: open.OpenPaise, Reason: "typed the wrong amount", At: cancelledAt,
		}}, o.PullEvents())

		changed, err = o.Cancel("again", canceller, "", cancelledAt.Add(time.Hour))
		require.NoError(t, err)
		require.False(t, changed, "cancelled once")
		require.Equal(t, "typed the wrong amount", o.CancelReason())
	}
}

func TestCancel_RefusesAnEntryMoneyHasTouched(t *testing.T) {
	t.Parallel()
	paid, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	require.NoError(t, paid.ApplyPayment(100, cancelledAt))
	used, err := openingpayable.New(input(open(-5000)))
	require.NoError(t, err)
	require.NoError(t, used.UseCredit(100, cancelledAt))
	for _, o := range []*openingpayable.OpeningPayable{paid, used} {
		_, err := o.Cancel("wrong", canceller, "", cancelledAt)
		require.ErrorIs(t, err, openingpayable.ErrSettled)
		require.True(t, o.CancelledAt().IsZero())
	}
}

func TestCancel_NeedsAReason(t *testing.T) {
	t.Parallel()
	o, err := openingpayable.New(input())
	require.NoError(t, err)
	_, err = o.Cancel("   ", canceller, "", cancelledAt)
	require.ErrorIs(t, err, openingpayable.ErrInvalid)
}

func TestCancel_ACancelledBillTakesNoNumber(t *testing.T) {
	t.Parallel()
	o, err := openingpayable.New(input(number("")))
	require.NoError(t, err)
	_, err = o.Cancel("wrong supplier", canceller, "", cancelledAt)
	require.NoError(t, err)
	_, err = o.FillNumber("INV-9", cancelledAt)
	require.ErrorIs(t, err, openingpayable.ErrCancelled)
}
