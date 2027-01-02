package jobwork_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

var actor = memberid.ID(ids.NewV7().String())

func TestCancel_AChallanNothingCameBackOn(t *testing.T) {
	t.Parallel()
	c := challan(t)
	c.PullEvents()
	require.ErrorIs(t, c.Cancel(" ", actor, now), jobwork.ErrInvalid, "a reason is required")
	require.NoError(t, c.Cancel("sent to the wrong job worker", actor, now))
	require.Equal(t, jobwork.StateCancelled, c.State())
	require.Equal(t, jobwork.Cancellation{At: now, Reason: "sent to the wrong job worker", By: actor}, c.Cancellation())
	require.Len(t, c.PullEvents(), 1)
	require.ErrorIs(t, c.Cancel("again", actor, now), jobwork.ErrCancelled)
	require.ErrorIs(t, c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 1}}}, now), jobwork.ErrCancelled)
}

func TestCancelReceipt_PutsTheBalanceBackAndReopens(t *testing.T) {
	t.Parallel()
	c := challan(t)
	require.NoError(t, c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, Lines: []jobwork.ReceiptLine{
		{LineNo: 1, QtyReturned: 900, QtyConsumed: 90, QtyLost: 10}, {LineNo: 2, QtyConsumed: 50}}}, now))
	require.Equal(t, jobwork.StateClosed, c.State())
	require.ErrorIs(t, c.Cancel("wrong challan", actor, now), jobwork.ErrHasReceipts)
	c.PullEvents()

	require.ErrorIs(t, c.CancelReceipt(2, "typed twice", actor, now), jobwork.ErrReceiptNotFound)
	require.ErrorIs(t, c.CancelReceipt(1, "", actor, now), jobwork.ErrInvalid)
	require.NoError(t, c.CancelReceipt(1, "typed twice", actor, now))
	require.Equal(t, jobwork.StateOpen, c.State())
	require.EqualValues(t, 1000, c.Lines()[0].Balance())
	require.EqualValues(t, 50, c.Lines()[1].Balance())
	r := c.Receipts()[0]
	require.NotNil(t, r.CancelledAt)
	require.Equal(t, "typed twice", r.CancelReason)
	require.Equal(t, actor.String(), r.CancelledBy)
	require.Len(t, c.PullEvents(), 1)
	require.ErrorIs(t, c.CancelReceipt(1, "again", actor, now), jobwork.ErrReceiptCancelled)

	require.NoError(t, c.Cancel("never sent", actor, now), "no live receipt is left")
}
