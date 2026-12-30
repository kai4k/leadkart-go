package openingreceivable_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

const canceller memberid.ID = "0193a1b2-0000-7000-8000-0000000000ee"

var cancelledAt = time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)

func TestCancel_AnUntouchedEntryIsCancelledOnce(t *testing.T) {
	t.Parallel()
	for _, in := range []openingreceivable.NewInput{input(open(250000)), input(open(-5000))} {
		o, err := openingreceivable.New(in)
		require.NoError(t, err)

		changed, err := o.Cancel("  typed the wrong amount ", canceller, "", cancelledAt, 0)

		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, in.OpenPaise, o.OpenPaise(), "the imported amount stays as history")
		require.Equal(t, "typed the wrong amount", o.CancelReason())
		require.Equal(t, cancelledAt, o.CancelledAt())
		require.Equal(t, canceller, o.CancelledBy())
		ev, ok := o.PullCancellation()
		require.True(t, ok)
		require.Equal(t, openingreceivable.Cancelled{
			ReceivableID: o.ID(), TenantID: o.TenantID(), LeadID: o.CustomerLeadID(),
			OpenPaise: in.OpenPaise, Reason: "typed the wrong amount", At: cancelledAt,
		}, ev)

		changed, err = o.Cancel("again", canceller, "", cancelledAt.Add(time.Hour), 0)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, "typed the wrong amount", o.CancelReason())
		_, ok = o.PullCancellation()
		require.False(t, ok)
	}
}

func TestCancel_Refusals(t *testing.T) {
	t.Parallel()
	o, err := openingreceivable.New(input())
	require.NoError(t, err)

	_, err = o.Cancel("wrong", canceller, "", cancelledAt, 100)
	require.ErrorIs(t, err, openingreceivable.ErrSettled, "credit or a credit note has moved on it")
	_, err = o.Cancel("   ", canceller, "", cancelledAt, 0)
	require.ErrorIs(t, err, openingreceivable.ErrInvalid)
	_, err = o.Cancel("wrong", "", "", cancelledAt, 0)
	require.ErrorIs(t, err, openingreceivable.ErrInvalid)
	require.True(t, o.CancelledAt().IsZero())
}

func TestCancel_ACancelledBillTakesNoNumber(t *testing.T) {
	t.Parallel()
	o, err := openingreceivable.New(input(number("")))
	require.NoError(t, err)
	_, err = o.Cancel("wrong customer", canceller, "", cancelledAt, 0)
	require.NoError(t, err)
	_, err = o.FillNumber("INV-9")
	require.ErrorIs(t, err, openingreceivable.ErrCancelled)
}
